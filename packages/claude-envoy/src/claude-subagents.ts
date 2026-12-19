// The subagents a Claude Code session starts, as their own records give them: each child's meta
// file and rows beside the session's transcript (`subagents/agent-<agentId>.meta.json` and
// `.jsonl`), the background work of its own its rows start and end, its task notification, and the
// end of the session's process.
import { readdir, readFile, stat } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  AgentStreamSubagentRoster,
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts"
import type { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ModContentBlock } from "../hooks/mod-protocol"
import {
  CLAUDE_PROVIDER,
  CLAUDE_THINKING_HIDDEN,
  type ClaudeStreamMessage,
  type ClaudeStreamPart,
  claudeResponseStreamId,
  claudeRowStreamId,
  partOf,
} from "./agent-stream-claude"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { claudeRowText } from "./claude-rows"
import { subagentTaskNotification } from "./claude-task-notifications"
import {
  CLAUDE_MONITOR_TOOL,
  claudeCallFields,
  fieldsOf,
  firstLine,
  isClaudeSubagentTool,
  stringOf,
} from "./claude-tool-kinds"
import { claudeResponseRow } from "./claude-transcript-events"
import { followTranscript, type TranscriptFollower } from "./codex/codex-transcript"

/** How many calls, result views, image rows and subagent calls the records keep, the newest. */
export const RECORDS_MAX = 512

/** How often the subagents' directory is read while a child started in this process is to be
 *  found or still runs, as often as the transcript follower reads a file that sends no change. */
const SUBAGENTS_POLL_MS = 500

/** A subagent's id as Claude Code names its files with it (`a` and hex digits on 2.1.310). */
const AGENT_ID = /^[\w-]{1,128}$/
const META_FILE = /^agent-([\w-]{1,128})\.meta\.json$/

/** The words a background call's result names its task by in a subagent's own rows, which carry
 *  no `toolUseResult`: a watch's `Monitor started (task <id>, …`, a command's `Command running in
 *  background with ID: <id>.` and a subagent's `agentId: <id>` (2.1.310). Read only to join a
 *  notice that names its task alone, with no `<tool-use-id>`, to the call. */
const WATCH_TASK = /^Monitor started \(task ([\w-]{1,128}),/m
const COMMAND_TASK = /^Command running in background with ID: ([\w-]{1,128})\./m
const AGENT_TASK = /^agentId: ([\w-]{1,128})/m

export interface CallRecord {
  readonly name: string
  readonly input: unknown
}

/** Background work of a child's own that one of its calls started, as `childBackgroundWork` reads
 *  it: its task's id where the result's words name one, and whether it is a `Monitor`'s watch. */
export interface ChildBackgroundWork {
  readonly task: string | undefined
  readonly watch: boolean
}

/** A subagent call the session made, until its child is found. */
interface StartRecord {
  readonly title: string | undefined
  readonly agent: string | undefined
  readonly background: boolean
  /** Read before the follower caught up: the call is an earlier process's or this one's. */
  readonly restored: boolean
}

/** What ended a child, each one of the child's own records, weakest first: its final response
 *  (`stop_reason: "end_turn"`), which a later row of the child's own reopens and which ends it only
 *  once no background work of its own runs on; its meta file's `finished`; its task notification,
 *  which says how it ended; and the end of this session's process, which ends a child no record
 *  ended as `incomplete`. */
const END_SOURCES = ["response", "meta", "notification", "process"] as const

interface ChildEnd {
  readonly state: AgentStreamSubagentState
  /** The time of the record that ended the child; for its meta file, which records none, the
   *  child's newest row. */
  readonly at: number | undefined
  readonly source: (typeof END_SOURCES)[number]
}

interface ChildCall extends AgentStreamSubagentCall {
  readonly id: string
  readonly status: AgentStreamToolStatus
}

interface Child {
  readonly id: string
  toolCallId: string
  title: string | undefined
  agent: string | undefined
  readonly background: boolean
  /** A row of the child reached this process while it watched: the child runs here. A child of an
   *  earlier process that ended with no end record for it reads `incomplete` instead. */
  live: boolean
  startedAt: number | undefined
  lastAt: number | undefined
  end: ChildEnd | undefined
  toolCount: number
  /** The calls of the child's already counted, its newest `RECORDS_MAX`. */
  readonly seen: Set<string>
  recent: readonly ChildCall[]
  readonly calls: Map<string, CallRecord>
  activity: string | undefined
  lastText: string | undefined
  follower: TranscriptFollower | undefined
  /** Whether the child's file is still on its first read, from the moment the child is linked. */
  reading: boolean
  /** A row of the child's own was read from its file: those rows, not its notification's words,
   *  say whether it waits on background work of its own (`notified`). */
  read: boolean
}

/** A child's state and the time it ended, as its own records say them. */
export interface ClaudeSubagentState {
  readonly state: AgentStreamSubagentState
  readonly endedAt: number | undefined
}

export function timeOf(value: unknown): number | undefined {
  const parsed = typeof value === "string" ? Date.parse(value) : Number.NaN
  return Number.isFinite(parsed) ? parsed : undefined
}

/** The meta file Claude Code writes beside the subagent `agentId`'s rows in `directory`, or
 *  undefined where it is not there or reads as no object. */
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

/** A child's state as its own records say it, where background work of its own still runs if
 *  `working`: a final response then ends it no more, since the child waits on that work and runs
 *  again once it ends. */
function childState(child: Child, working: boolean): ClaudeSubagentState {
  if (child.end?.source === "response" && working) return { endedAt: undefined, state: "running" }
  return {
    endedAt: child.end?.source === "meta" ? (child.end.at ?? child.lastAt) : child.end?.at,
    state: child.end?.state ?? (child.live ? "running" : "incomplete"),
  }
}

/** The background work the child's call `call` started, as its result `content` reads: a
 *  `Monitor`'s watch, which always runs on, and a command or a subagent started with
 *  `run_in_background`. Undefined for any other call. */
function childBackgroundWork(call: CallRecord, content: unknown): ChildBackgroundWork | undefined {
  const text = claudeRowText(content)
  if (call.name === CLAUDE_MONITOR_TOOL) return { task: WATCH_TASK.exec(text)?.[1], watch: true }
  if (fieldsOf(call.input)?.["run_in_background"] !== true) return undefined
  const named =
    call.name === "Bash" ? COMMAND_TASK : isClaudeSubagentTool(call.name) ? AGENT_TASK : undefined
  return named === undefined ? undefined : { task: named.exec(text)?.[1], watch: false }
}

/**
 * A subagent's own rows, oldest first, as the session's rows are read from its transcript: each
 * API response one assistant message of its text, thinking and calls, each result of a call, and
 * each prompt the child was handed.
 */
function childMessages(
  rows: readonly Record<string, unknown>[],
  agentId: string,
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
          response.parts.push(partOf(block as ModContentBlock))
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
    for (const block of results) {
      const toolCallId = block["tool_use_id"] as string
      const toolName = names.get(toolCallId)
      messages.push({
        content: claudeRowText(block["content"]),
        isError: block["is_error"] === true,
        role: "toolResult",
        timestamp,
        toolCallId,
        ...(toolName === undefined ? {} : { toolName }),
      })
    }
    const uuid = stringOf(row["uuid"])
    if (results.length > 0 || uuid === undefined) continue
    const parts = blocks.map(partOf).filter((part) => part.type !== "text" || part.text !== "")
    if (parts.length === 0) continue
    messages.push({
      content: parts,
      role: "user",
      streamId: claudeRowStreamId("user", uuid),
      tag: uuid,
      timestamp,
    })
  }
  return messages
}

export interface ClaudeSubagentsOptions {
  /** Claude Code's own id of the session, which names the directory of its subagents' files. */
  readonly sessionId: string
  readonly publisher: Pick<AgentStreamPublisher, "adapterPage" | "mintCursor">
  readonly warn: (text: string) => void
  readonly pollMs?: number
  /** A child changed, or how many the records forgot did: the list goes out again. */
  readonly changed: () => void
  /** A task tool's result in a child's rows: the to-do list's fold reads it, at once where `live`,
   *  the child running in this process once the session's transcript is read through. */
  readonly taskResult: (
    call: CallRecord,
    toolCallId: string,
    failed: boolean,
    at: number | undefined,
    live: boolean,
  ) => void
  /** The records let go of the child `id`, which the call `toolCallId` started, as it stood. */
  readonly forgot: (toolCallId: string, id: string, stood: ClaudeSubagentState) => void
  /** A call of the child `agentId`'s own started background work that runs on (`work`), its
   *  result read while this process watched where `live`. */
  readonly runsOn: (
    agentId: string,
    toolCallId: string,
    work: ChildBackgroundWork,
    live: boolean,
  ) => void
  /** A task notification Claude Code handed the child `agentId` as a row of its own, at `at`. */
  readonly notice: (agentId: string, text: string, at: number | undefined) => void
  /** Whether background work of the child `agentId`'s own that `runsOn` named still runs. */
  readonly working: (agentId: string) => boolean
  /** The status of the result of a child's call whose work runs on, as `runsOn` and the records
   *  of that work's end say it; undefined for any other call. */
  readonly callStatus: (toolCallId: string) => AgentStreamToolStatus | undefined
}

/**
 * The subagents of one Claude Code session. A subagent is found by the meta file Claude Code
 * writes beside the transcript, which names the call that started it (`toolUseId`), or by its
 * call's result (`toolUseResult.agentId`), which is the join of the two and nothing else of the
 * child: its state, outcome and times are its own records', and its call's result stays on the
 * call's row. Its rows are followed while it runs. It ends with its final response, its meta
 * file's `finished`, or, where it runs in the background, its task notification (`notified`); a
 * record that it stopped ends it only once no background work of its own runs on.
 * Past the most a `subagents` frame lists, the records let go of a child
 * (`AgentStreamSubagentRoster`), and a later record of it finds it no more. One let go of while it
 * ran is counted as running until its meta file or its task notification says it ended, or the
 * session's process ends.
 */
export class ClaudeSubagents {
  readonly #options: ClaudeSubagentsOptions
  readonly #starts = new Map<string, StartRecord>()
  readonly #children = new AgentStreamSubagentRoster<Child>({
    forget: (child) => this.#forget(child),
    state: (child) => this.#state(child).state,
  })
  /** The call each meta file read names, so a meta file of no call of this session's is not read
   *  again at each poll. */
  readonly #metaCalls = new Map<string, string>()
  /** The children the records let go of while they ran in the foreground, whose meta file's
   *  `finished` ends them; a background one's task notification does (`notified`). */
  readonly #leftOutForeground = new Set<string>()
  #directory: string | undefined
  #caughtUp = false
  #stopped = false
  #poll: ReturnType<typeof setInterval> | undefined
  #scanning = false

  constructor(options: ClaudeSubagentsOptions) {
    this.#options = options
  }

  /** The follower found the session's transcript at `path`: its subagents' files are beside it. */
  transcript(path: string): void {
    this.#directory = join(dirname(path), this.#options.sessionId, "subagents")
    for (const child of this.#children.values()) this.#follow(child)
    this.#watchSubagents()
  }

  /** The follower has read the transcript through. */
  caughtUp(): void {
    this.#caughtUp = true
    void this.#scan()
  }

  /** The session's process ended: a child with no end record, or one that stopped with
   *  background work of its own still running, reads `incomplete`, and so does each child the
   *  records let go of while it ran; whether one did. */
  ended(): boolean {
    let changed = this.#children.runningOmitted > 0
    for (const child of this.#children.values()) {
      if (child.end === undefined || this.#state(child).state === "running") {
        child.end = { at: undefined, source: "process", state: "incomplete" }
        changed = true
      }
    }
    this.#children.endLeftOut()
    this.#leftOutForeground.clear()
    return changed
  }

  stop(): void {
    this.#stopped = true
    clearInterval(this.#poll)
    this.#poll = undefined
    for (const child of this.#children.values()) {
      child.follower?.stop()
      child.follower = undefined
    }
  }

  /** A subagent call the session made, as the call `toolCallId` with `input`. */
  started(toolCallId: string, input: unknown): void {
    const args = fieldsOf(input)
    rememberBoundedEntry(
      this.#starts,
      toolCallId,
      {
        agent: stringOf(args?.["subagent_type"]),
        background: args?.["run_in_background"] === true,
        restored: !this.#caughtUp,
        title: firstLine(args?.["description"]) ?? firstLine(args?.["prompt"]),
      },
      RECORDS_MAX,
    )
    this.#watchSubagents()
  }

  /** The result of the subagent call `toolCallId`, which joins the call to the child its record
   *  names (`agentId`), and says nothing of the child itself; the child's id, where it names one. */
  result(toolCallId: string, agentId: unknown): string | undefined {
    const start = this.#starts.get(toolCallId)
    this.#starts.delete(toolCallId)
    const id = stringOf(agentId)
    if (id === undefined || !AGENT_ID.test(id)) return undefined
    this.#link(id, toolCallId, undefined, start)
    return id
  }

  /** The child `id`'s state, where the records keep the child. */
  state(id: string): ClaudeSubagentState | undefined {
    const child = this.#children.get(id)
    return child === undefined ? undefined : this.#state(child)
  }

  /**
   * A task notification ended the background work of the call `toolCallId` or the task `task` as
   * `ended`, at `at`. Claude Code says a child it runs in the background completed at each of its
   * stops, also where the child stopped with background work of its own still running and runs
   * again once that work ends. So where the child's own rows are read, they decide: the
   * notification ends the child where they hold no such work still running, read through to their
   * end first, since Claude Code writes them before the notification. Where none is read, or the
   * file is gone, or the records let go of the child while it ran, so that its rows are read no
   * more, only the notification's words say which of the two stops it was (`waits`).
   */
  notified(
    toolCallId: string | undefined,
    task: string | undefined,
    ended: "completed" | "failed",
    at: number | undefined,
    waits: boolean,
  ): void {
    const child = [...this.#children.values()].find(
      (known) => known.toolCallId === toolCallId || known.id === task,
    )
    if (child === undefined) {
      const stopped = ended === "failed" || !waits
      if (task !== undefined && stopped && this.#children.leftOutEnded(task, ended)) {
        this.#options.changed()
      }
      return
    }
    if (ended === "failed") {
      this.#end(child, ended, at, "notification")
      return
    }
    void this.#readThrough(child).then((read) => {
      if (this.#stopped || this.#children.get(child.id) !== child) return
      if (read ? this.#options.working(child.id) : waits) return
      this.#end(child, ended, at, "notification")
    })
  }

  /** How many children the records let go of past `AGENT_STREAM_TOOL_LIMITS.subagents`. */
  get omitted(): number {
    return this.#children.omitted
  }

  /** Of those, how many no record ended. */
  get runningOmitted(): number {
    return this.#children.runningOmitted
  }

  /** The status the children of the subagent call `toolCallId` give it, those the records let go
   *  of included (`AgentStreamSubagentRoster`'s `callStatus`); undefined where the records know
   *  none of them. */
  callStatus(toolCallId: string): AgentStreamToolStatus | undefined {
    return this.#children.callStatus(toolCallId)
  }

  list(): AgentStreamSubagent[] {
    const { activityChars, entryChars, outcomeChars } = AGENT_STREAM_TOOL_LIMITS
    return [...this.#children.values()].map((child) => {
      const { endedAt, state } = this.#state(child)
      const finished = state === "completed" || state === "failed"
      const transcript = this.#options.publisher.mintCursor(`s:${child.id}`)
      return {
        id: child.id,
        toolCallId: child.toolCallId,
        title: capAgentStreamText(child.title ?? child.agent ?? child.id, entryChars),
        ...(child.agent === undefined ? {} : { agent: capAgentStreamLine(child.agent) }),
        state,
        ...(finished && child.lastText !== undefined
          ? { outcome: capAgentStreamText(child.lastText, outcomeChars) }
          : {}),
        ...(child.startedAt === undefined ? {} : { startedAt: child.startedAt }),
        ...(endedAt === undefined ? {} : { endedAt }),
        toolCount: child.toolCount,
        ...(child.activity === undefined
          ? {}
          : { activity: capAgentStreamText(child.activity, activityChars) }),
        ...(child.recent.length === 0
          ? {}
          : {
              recentCalls: child.recent.map(({ id, title, toolName, ...call }) => ({
                ...call,
                status: this.#options.callStatus(id) ?? call.status,
                toolName: capAgentStreamLine(toolName),
                ...(title === undefined ? {} : { title: capAgentStreamLine(title) }),
              })),
            }),
        ...(transcript === undefined ? {} : { transcript }),
      }
    })
  }

  /** The page of a subagent's own rows a cursor's body after `s:` names: `<agentId>` or
   *  `<agentId>:<end>`. */
  async page(sessionID: string, rest: string): Promise<AgentStreamHistoryPage | undefined> {
    const [agentId, endText, ...extra] = rest.split(":")
    const child = agentId === undefined ? undefined : this.#children.get(agentId)
    const end = endText === undefined ? undefined : Number(endText)
    if (
      child === undefined ||
      this.#directory === undefined ||
      extra.length > 0 ||
      (end !== undefined && !(Number.isSafeInteger(end) && end >= 0))
    ) {
      return undefined
    }
    const text = await readFile(join(this.#directory, `agent-${child.id}.jsonl`), "utf8").catch(
      () => undefined,
    )
    if (text === undefined) return undefined
    const rows = text.split("\n").flatMap((line) => {
      try {
        const row = fieldsOf(JSON.parse(line))
        return row === undefined ? [] : [row]
      } catch {
        return []
      }
    })
    const messages = childMessages(rows, child.id)
    const { publisher } = this.#options
    return publisher.adapterPage(sessionID, messages.slice(0, end ?? messages.length), (start) =>
      publisher.mintCursor(`s:${child.id}:${start}`),
    )
  }

  #link(
    agentId: string,
    toolCallId: string,
    agentType: string | undefined,
    start: StartRecord | undefined,
  ): Child | undefined {
    const known = this.#children.get(agentId)
    if (known !== undefined) {
      known.toolCallId = toolCallId
      known.agent ??= agentType
      return known
    }
    const omitted = this.#children.omitted
    const child = this.#children.child(agentId, () => ({
      activity: undefined,
      agent: agentType ?? start?.agent,
      background: start?.background ?? false,
      calls: new Map(),
      end: undefined,
      follower: undefined,
      id: agentId,
      lastAt: undefined,
      lastText: undefined,
      live: start === undefined ? this.#caughtUp : !start.restored,
      read: false,
      reading: false,
      recent: [],
      seen: new Set(),
      startedAt: undefined,
      title: start?.title,
      toolCallId,
      toolCount: 0,
    }))
    if (child !== undefined) this.#follow(child)
    if (child !== undefined || this.#children.omitted !== omitted) this.#options.changed()
    return child
  }

  /** Lets go of `child`, handing on how it stood, which its call's background result reads. */
  #forget(child: Child): void {
    child.follower?.stop()
    const stood = this.#state(child)
    if (!child.background && !agentStreamSubagentEnded(stood.state)) {
      rememberBounded(this.#leftOutForeground, child.id, RECORDS_MAX)
      this.#watchSubagents()
    }
    this.#options.forgot(child.toolCallId, child.id, stood)
  }

  #state(child: Child): ClaudeSubagentState {
    return childState(child, this.#options.working(child.id))
  }

  /** Whether the child's file is followed, still there, and holds rows of the child's own, read
   *  through to its end. */
  async #readThrough(child: Child): Promise<boolean> {
    const { follower } = child
    if (follower === undefined || this.#directory === undefined) return false
    const path = join(this.#directory, `agent-${child.id}.jsonl`)
    const there = await stat(path).then(
      () => true,
      () => false,
    )
    if (!there) return false
    await follower.read()
    return child.read
  }

  /** Follows the child's file. The bytes it holds when the child is linked are its rows so far;
   *  a row written after them reached this process while it watched. */
  #follow(child: Child): void {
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
        if (this.#stopped || this.#children.get(child.id) !== child) return
        const follower = followTranscript(
          path,
          (line, at) => this.#childLine(child, line, at.start >= held),
          { name: "Claude Code subagent", warn: this.#options.warn },
        )
        child.follower = follower
        void follower.read().then(() => {
          if (child.follower !== follower) return
          child.reading = false
          this.#options.changed()
          if (child.end !== undefined && child.end.source !== "response") this.#unfollow(child)
        })
      })
  }

  /** Stops following an ended child once its file is read through. */
  #unfollow(child: Child): void {
    const follower = child.follower
    if (follower === undefined || child.reading) return
    void follower.read().then(() => {
      if (child.follower !== follower) return
      follower.stop()
      child.follower = undefined
    })
  }

  #childLine(child: Child, line: string, written: boolean): void {
    if (this.#stopped) return
    let parsed: unknown
    try {
      parsed = JSON.parse(line)
    } catch {
      return
    }
    const row = fieldsOf(parsed)
    if (row === undefined || row["isSidechain"] !== true || row["agentId"] !== child.id) return
    child.read = true
    const time = timeOf(row["timestamp"])
    if (time !== undefined) {
      child.startedAt = Math.min(child.startedAt ?? time, time)
      child.lastAt = Math.max(child.lastAt ?? time, time)
    }
    if (written && !child.live) {
      child.live = true
      this.#watchSubagents()
    }
    const message = fieldsOf(row["message"])
    const notice = subagentTaskNotification(row)
    if (row["type"] === "assistant" && message?.["stop_reason"] === "end_turn") {
      this.#end(child, "completed", time, "response")
    } else if (
      child.end?.source === "response" &&
      (row["type"] === "assistant" ||
        (row["type"] === "user" && (row["isMeta"] !== true || notice !== undefined)))
    ) {
      // A row of the child's own after its final response: it was handed more, such as a notice
      // of its own background work, and runs again.
      child.end = undefined
    }
    if (notice !== undefined) this.#options.notice(child.id, notice, time)
    this.#options.changed()
    const content = message?.["content"]
    if (!Array.isArray(content)) return
    for (const value of content) {
      const block = fieldsOf(value)
      if (block === undefined) continue
      const { id, input, name, text } = block
      if (row["type"] === "assistant") {
        if (block["type"] === "text" && typeof text === "string" && text.trim() !== "") {
          child.lastText = text
          child.activity = firstLine(text)
        } else if (
          block["type"] === "tool_use" &&
          typeof id === "string" &&
          typeof name === "string"
        ) {
          if (child.seen.has(id)) continue
          rememberBounded(child.seen, id, RECORDS_MAX)
          child.toolCount += 1
          const { kind, title } = claudeCallFields(name, input)
          const call: ChildCall = {
            id,
            ...(kind === undefined ? {} : { kind }),
            status: "in_progress",
            ...(title === undefined ? {} : { title }),
            toolName: name,
          }
          child.recent = [...child.recent, call].slice(-AGENT_STREAM_TOOL_LIMITS.recentCalls)
          child.activity = title ?? name
          rememberBoundedEntry(child.calls, id, { input, name }, RECORDS_MAX)
        }
      } else if (row["type"] === "user") {
        const toolCallId = block["tool_use_id"]
        if (block["type"] !== "tool_result" || typeof toolCallId !== "string") continue
        const failed = block["is_error"] === true
        const call = child.calls.get(toolCallId)
        child.calls.delete(toolCallId)
        const work =
          failed || call === undefined ? undefined : childBackgroundWork(call, block["content"])
        if (work !== undefined) {
          this.#options.runsOn(child.id, toolCallId, work, child.live && this.#caughtUp)
        }
        const status = failed ? "failed" : work === undefined ? "completed" : "in_progress"
        child.recent = child.recent.map((recent) =>
          recent.id === toolCallId ? { ...recent, status } : recent,
        )
        if (call !== undefined) {
          this.#options.taskResult(call, toolCallId, failed, time, child.live && this.#caughtUp)
        }
      }
    }
  }

  /** Ends `child` as `state` by the record `source`, at the time of that record. A stronger
   *  record than the one that ended the child keeps the time it ended at; only a task
   *  notification says how it ended. A later row of its final response moves its end there. */
  #end(
    child: Child,
    state: AgentStreamSubagentState,
    at: number | undefined,
    source: ChildEnd["source"],
  ): void {
    const previous = child.end
    if (previous === undefined) {
      child.end = { at, source, state }
    } else if (source === "response" && previous.source === "response") {
      child.end = { ...previous, at: at ?? previous.at }
    } else if (END_SOURCES.indexOf(source) > END_SOURCES.indexOf(previous.source)) {
      child.end = {
        at: previous.at ?? at,
        source,
        state: source === "notification" ? state : previous.state,
      }
    } else {
      return
    }
    this.#options.changed()
    if (source !== "response") this.#unfollow(child)
  }

  /** Reads the subagents' directory now, and again each poll while a child this process started
   *  is to be found or still runs. */
  #watchSubagents(): void {
    if (this.#stopped || this.#directory === undefined) return
    void this.#scan()
    if (this.#poll !== undefined || !this.#watching()) return
    this.#poll = setInterval(() => void this.#scan(), this.#options.pollMs ?? SUBAGENTS_POLL_MS)
    this.#poll.unref?.()
  }

  #watching(): boolean {
    if (this.#leftOutForeground.size > 0) return true
    for (const start of this.#starts.values()) if (!start.restored) return true
    for (const child of this.#children.values())
      if (child.live && (child.end === undefined || child.end.source === "response")) return true
    return false
  }

  /** Links each meta file that names a subagent call of the session's to its child, and ends a
   *  child whose meta file says it `finished`. Claude Code writes `finished` at each stop of a child
   *  it runs in the background, waiting or not, and takes it back as the child's next run starts,
   *  which can be after a row of that run is read; so it ends such a child only where the child's
   *  rows end with its final response and hold no background work of its own still running. A
   *  child the records let go of while it ran in the foreground ends with its meta file too. */
  async #scan(): Promise<void> {
    const directory = this.#directory
    if (this.#scanning || this.#stopped || directory === undefined) return
    this.#scanning = true
    try {
      const names = await readdir(directory).catch(() => [] as string[])
      for (const name of names) {
        const agentId = META_FILE.exec(name)?.[1]
        if (agentId !== undefined && this.#leftOutForeground.has(agentId)) {
          const meta = await readMeta(directory, agentId)
          if (this.#stopped || meta?.["finished"] !== true) continue
          this.#leftOutForeground.delete(agentId)
          if (this.#children.leftOutEnded(agentId, "completed")) this.#options.changed()
          continue
        }
        const known = agentId === undefined ? undefined : this.#children.get(agentId)
        if (
          agentId === undefined ||
          (known?.end !== undefined && known.end.source !== "response")
        ) {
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
        const child = this.#link(agentId, toolCallId, stringOf(meta?.["agentType"]), start)
        if (child === undefined) continue
        child.title ??= firstLine(meta?.["description"])
        const stopped =
          !child.background ||
          (child.end?.source === "response" && !this.#options.working(child.id))
        if (meta?.["finished"] === true && stopped) this.#end(child, "completed", undefined, "meta")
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

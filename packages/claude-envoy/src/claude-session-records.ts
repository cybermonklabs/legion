// What a Claude Code session's own records say beyond its conversation's rows: the to-do list its
// task tools keep, the subagents it starts, and the bytes of the images its rows hold. Read from
// the session's transcript as the follower reads it, Claude Code's task store, and each subagent's
// files beside the transcript (`subagents/agent-<agentId>.meta.json` and `.jsonl`).
import { open, readdir, readFile, stat } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  type AgentStreamSubagentState,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  agentStreamSubagentToEvict,
  capAgentStreamText,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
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
import {
  type ClaudeTaskChange,
  ClaudeTaskList,
  readClaudeTaskStore,
  storedPlan,
  taskId,
} from "./claude-task-list"
import { taskNotificationField, transcriptTaskNotification } from "./claude-task-notifications"
import {
  claudeCallFields,
  claudeResultView,
  fieldsOf,
  firstLine,
  imageSource,
  isClaudeSubagentTool,
  todoWriteEntries,
} from "./claude-tool-kinds"
import { claudeResponseRow } from "./claude-transcript-events"
import { followTranscript, type TranscriptFollower } from "./codex/codex-transcript"

/** How many calls, result views and image rows the records keep, the newest. */
const RECORDS_MAX = 512

/** How often the subagents' directory is read while a child started in this process is to be
 *  found or still runs, as often as the transcript follower reads a file that sends no change. */
const SUBAGENTS_POLL_MS = 500

/** A subagent's id as Claude Code names its files with it (`a` and hex digits on 2.1.310). */
const AGENT_ID = /^[\w-]{1,128}$/
const META_FILE = /^agent-([\w-]{1,128})\.meta\.json$/

/** Where a row of the session's transcript is, in bytes. */
export interface ClaudeRowAt {
  readonly start: number
  readonly length: number
}

interface CallRecord {
  readonly name: string
  readonly input: unknown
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
 *  (`stop_reason: "end_turn"`), which a later row of the child's own reopens; its meta file's
 *  `finished`; its task notification, which says how it ended; and the end of this session's
 *  process, which ends a child no record ended as `incomplete`. */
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
}

/** How a call's work that runs on in the background ended, and when. */
interface BackgroundEnd {
  readonly status: "completed" | "failed" | "incomplete"
  readonly at: number | undefined
}

/**
 * A call whose result says its work runs on in the background: a command's background task
 * (`toolUseResult.backgroundTaskId`), which its task notification ends, or a subagent Claude Code
 * launched to run on (`status: "async_launched"`, `isAsync`), which ends as its child's own
 * records say. Its result reads `in_progress` until then.
 */
interface BackgroundCall {
  /** The id the work's task notification names it by: the background task's, or the child's. */
  readonly task: string
  readonly subagent: boolean
  /** Its result was read while this process watched: the work of an earlier process that no
   *  record ended reads `incomplete`. */
  readonly live: boolean
  end: BackgroundEnd | undefined
  /** The status and end its result last went out with, so only a change of them draws it again. */
  drawn: string | undefined
}

/** A result's status and end, as `ClaudeSessionRecords`' `resultStatus` gives them. */
export interface ClaudeResultStatus {
  readonly status: AgentStreamToolStatus
  readonly endedAt?: number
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
}

export interface ClaudeSessionRecordsOptions {
  readonly configDir: string
  /** Claude Code's own id of the session, which names its transcript and its task store. */
  readonly sessionId: string
  readonly framesSubject: () => string
  readonly publisher: Pick<
    AgentStreamPublisher,
    "adapterPage" | "mintCursor" | "redrawResult" | "setPlan" | "setSubagents"
  >
  readonly warn: (text: string) => void
  /** Reads the session's transcript through to its end, so every row of the session's written
   *  before a subagent's row is read before that row's task is looked up in the store. */
  readonly readThrough?: () => Promise<void> | undefined
  readonly pollMs?: number
}

function timeOf(value: unknown): number | undefined {
  const parsed = typeof value === "string" ? Date.parse(value) : Number.NaN
  return Number.isFinite(parsed) ? parsed : undefined
}

function textOf(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined
}

/** A child's state and the time it ended, as its own records say them. */
function childState(child: Child): {
  readonly state: AgentStreamSubagentState
  readonly endedAt: number | undefined
} {
  return {
    endedAt: child.end?.source === "meta" ? (child.end.at ?? child.lastAt) : child.end?.at,
    state: child.end?.state ?? (child.live ? "running" : "incomplete"),
  }
}

/** What a background call's result reads, as `BackgroundCall`'s `drawn` keeps it. */
function drawnStatus({ endedAt, status }: ClaudeResultStatus): string {
  return `${status}:${endedAt ?? ""}`
}

/** Whether a row's content holds an image block, itself or inside a tool result. */
function holdsImage(content: readonly unknown[]): boolean {
  return content.some((value) => {
    if (imageSource(value) !== undefined) return true
    const inner = fieldsOf(value)?.["content"]
    return Array.isArray(inner) && inner.some((block) => imageSource(block) !== undefined)
  })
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
    const uuid = textOf(row["uuid"])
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

/** The row at `at` of the file `path`, or undefined where it no longer reads as one. */
async function rowAt(path: string, at: ClaudeRowAt): Promise<Record<string, unknown> | undefined> {
  const file = await open(path, "r").catch(() => undefined)
  if (file === undefined) return undefined
  try {
    const buffer = Buffer.alloc(at.length)
    const { bytesRead } = await file.read(buffer, 0, at.length, at.start)
    return bytesRead === at.length ? fieldsOf(JSON.parse(buffer.toString("utf8"))) : undefined
  } catch {
    return undefined
  } finally {
    await file.close()
  }
}

/**
 * The records of one Claude Code session behind its live view. The transcript follower hands it
 * each row of the session's transcript in file order (`row`), from the first, so a process that
 * takes a session up reads them as the one that ran it did; once the follower has read the file
 * through (`caughtUp`), every change goes out at once.
 *
 * The to-do list folds the task tools' updates of the session and of each subagent, each at its
 * result's time, so in the order Claude Code applied them. A create's id is its result row's
 * `toolUseResult.task.id`; a subagent's rows carry no `toolUseResult`, so its create's id is the
 * one Claude Code's task store gives the task it created. A taken-up session's list is the store's,
 * where Claude Code keeps one for it, and the fold's elsewhere (`TodoWrite`).
 *
 * A subagent is found by the meta file Claude Code writes beside the transcript, which names the
 * call that started it (`toolUseId`), or by its call's result (`toolUseResult.agentId`), which is
 * the join of the two and nothing else of the child: its state, outcome and times are its own
 * records', and its call's result stays on the call's row. Its rows are followed while it runs. It
 * ends with its final response, its meta file's `finished`, or, where it runs in the background,
 * its task notification, in whichever shape Claude Code writes that (`transcriptTaskNotification`).
 *
 * A call whose work runs on in the background (`BackgroundCall`) reads `in_progress` until the
 * record of that work's end, and its result is drawn again whenever what it reads changes.
 */
export class ClaudeSessionRecords {
  readonly #options: ClaudeSessionRecordsOptions
  readonly #calls = new Map<string, CallRecord>()
  readonly #starts = new Map<string, StartRecord>()
  readonly #children = new Map<string, Child>()
  readonly #resultViews = new Map<string, AgentStreamToolResultView>()
  readonly #imageRows = new Map<string, ClaudeRowAt>()
  /** The call each meta file read names, so a meta file of no call of this session's is not read
   *  again at each poll. */
  readonly #metaCalls = new Map<string, string>()
  readonly #tasks = new ClaudeTaskList()
  /** The store reads a subagent's creates wait on, one after another, so two creates of one
   *  subject never take one task. */
  #storeReads: Promise<void> = Promise.resolve()
  /** A subagent's creates whose subject a create of the session's own still waits for its result
   *  with, each read again once a result of the session's creates is read. */
  readonly #waitingCreates: (() => Promise<void>)[] = []
  readonly #background = new Map<string, BackgroundCall>()
  readonly #followed = Promise.withResolvers<void>()
  #transcript: string | undefined
  #subagents: string | undefined
  #caughtUp = false
  #stopped = false
  #poll: ReturnType<typeof setInterval> | undefined
  #scanning = false
  #scheduled = false
  #planChanged = false
  #childrenChanged = false
  #backgroundChanged = false
  /** How many children the records let go of past `AGENT_STREAM_TOOL_LIMITS.subagents`. */
  #subagentsOmitted = 0
  /** How many times a live change has published the list, which a restore's store read that
   *  started before one of them must not undo. */
  #planPublished = 0

  constructor(options: ClaudeSessionRecordsOptions) {
    this.#options = options
  }

  /** The follower found the session's transcript at `path`: its subagents' files are beside it. */
  transcript(path: string): void {
    if (this.#stopped) return
    this.#transcript = path
    this.#subagents = join(dirname(path), this.#options.sessionId, "subagents")
    for (const child of this.#children.values()) this.#follow(child)
    this.#watchSubagents()
  }

  /** One row of the session's transcript, in file order, and where it is in the file. */
  row(row: Record<string, unknown>, at: ClaudeRowAt): void {
    if (
      this.#stopped ||
      row["sessionId"] !== this.#options.sessionId ||
      row["isSidechain"] === true ||
      row["agentId"] !== undefined
    ) {
      return
    }
    const time = timeOf(row["timestamp"])
    const message = fieldsOf(row["message"])
    const content = message?.["content"]
    if (row["type"] === "assistant") {
      if (!Array.isArray(content)) return
      for (const value of content) {
        const block = fieldsOf(value)
        const { id, input, name } = block ?? {}
        if (block?.["type"] !== "tool_use" || typeof id !== "string" || typeof name !== "string") {
          continue
        }
        rememberBoundedEntry(this.#calls, id, { input, name }, RECORDS_MAX)
        if (isClaudeSubagentTool(name)) this.#started(id, input)
      }
      return
    }
    const notification = transcriptTaskNotification(row)
    if (notification !== undefined) {
      this.#notification(notification, time)
      return
    }
    if (row["type"] !== "user" || !Array.isArray(content)) return
    const uuid = textOf(row["uuid"])
    if (uuid !== undefined && holdsImage(content)) {
      rememberBoundedEntry(this.#imageRows, uuid, at, RECORDS_MAX)
    }
    const results = content.flatMap((value) => {
      const block = fieldsOf(value)
      const id = block?.["tool_use_id"]
      return block?.["type"] === "tool_result" && typeof id === "string"
        ? [{ failed: block["is_error"] === true, id }]
        : []
    })
    // Claude Code writes one result to a row, and the row's record is that result's.
    const record = results.length === 1 ? row["toolUseResult"] : undefined
    for (const { failed, id } of results) this.#result(id, failed, record, time)
  }

  /** The follower has read the transcript through: the list and the subagents go out. */
  caughtUp(): void {
    if (this.#stopped || this.#caughtUp) return
    this.#caughtUp = true
    this.#followed.resolve()
    void this.#restorePlan()
    this.#childrenChanged = true
    this.#schedule()
    void this.#scan()
  }

  /** The session's process ended: a child or other background work with no end record reads
   *  `incomplete`. */
  ended(): void {
    if (this.#stopped) return
    for (const child of this.#children.values()) {
      if (child.end === undefined) {
        child.end = { at: undefined, source: "process", state: "incomplete" }
        this.#childrenChanged = true
      }
    }
    for (const call of this.#background.values()) {
      if (call.end === undefined) {
        call.end = { at: undefined, status: "incomplete" }
        this.#backgroundChanged = true
      }
    }
    this.#flush()
  }

  stop(): void {
    this.#stopped = true
    this.#followed.resolve()
    clearInterval(this.#poll)
    this.#poll = undefined
    for (const child of this.#children.values()) {
      child.follower?.stop()
      child.follower = undefined
    }
  }

  /** The view a live result's row recorded (`claudeResultView`). */
  resultView(toolCallId: string): AgentStreamToolResultView | undefined {
    return this.#resultViews.get(toolCallId)
  }

  /** The status of the result of the call `toolCallId` whose work runs on in the background
   *  (`BackgroundCall`), and when that work ended; undefined for any other call, whose result's own
   *  row says how it ended. */
  resultStatus(toolCallId: string): ClaudeResultStatus | undefined {
    const call = this.#background.get(toolCallId)
    return call === undefined ? undefined : this.#backgroundStatus(call)
  }

  /** The session's whole list right after the update the call `toolCallId` made. */
  planView(toolCallId: string): AgentStreamToolResultView | undefined {
    const plan = this.#tasks.after(toolCallId)
    return plan === undefined ? undefined : { kind: "plan", plan }
  }

  /**
   * The answer to a cursor the session's publisher minted for these records: `s:<agentId>` and
   * `s:<agentId>:<end>`, a page of a subagent's own rows. The subagent is looked up among the ones
   * the session's records hold, so a cursor names no file of its own.
   */
  async answerCursor(sessionID: string, body: string): Promise<AgentStreamHistoryPage | undefined> {
    return body.startsWith("s:") ? this.#childPage(sessionID, body.slice(2)) : undefined
  }

  /** The base64 bytes of the image `claudeImages` listed as `locator`, read again from the
   *  transcript row that holds it, among the rows the records hold; undefined for any other. */
  async imageData(locator: string): Promise<string | undefined> {
    const [uuid, toolCallId, indexText, ...extra] = locator.split(":")
    const at = uuid === undefined ? undefined : this.#imageRows.get(uuid)
    const index = Number(indexText)
    const path = this.#transcript
    if (
      uuid === undefined ||
      toolCallId === undefined ||
      at === undefined ||
      path === undefined ||
      extra.length > 0 ||
      !Number.isSafeInteger(index) ||
      index < 0
    ) {
      return undefined
    }
    const row = await rowAt(path, at)
    if (row?.["uuid"] !== uuid) return undefined
    const content = fieldsOf(row["message"])?.["content"]
    const holder =
      toolCallId === ""
        ? content
        : Array.isArray(content)
          ? content
              .map(fieldsOf)
              .find(
                (block) => block?.["type"] === "tool_result" && block["tool_use_id"] === toolCallId,
              )?.["content"]
          : undefined
    if (!Array.isArray(holder)) return undefined
    return holder.flatMap((block) => imageSource(block) ?? [])[index]?.data
  }

  #started(toolCallId: string, input: unknown): void {
    const args = fieldsOf(input)
    rememberBoundedEntry(
      this.#starts,
      toolCallId,
      {
        agent: textOf(args?.["subagent_type"]),
        background: args?.["run_in_background"] === true,
        restored: !this.#caughtUp,
        title: firstLine(args?.["description"]) ?? firstLine(args?.["prompt"]),
      },
      RECORDS_MAX,
    )
    this.#watchSubagents()
  }

  #result(
    toolCallId: string,
    failed: boolean,
    toolUseResult: unknown,
    at: number | undefined,
  ): void {
    const call = this.#calls.get(toolCallId)
    this.#calls.delete(toolCallId)
    const view = claudeResultView(call?.name, toolUseResult)
    if (view !== undefined) rememberBoundedEntry(this.#resultViews, toolCallId, view, RECORDS_MAX)
    if (call === undefined) return
    const record = fieldsOf(toolUseResult)
    if (!isClaudeSubagentTool(call.name)) {
      const task = failed ? undefined : textOf(record?.["backgroundTaskId"])
      if (task !== undefined) this.#runsOn(toolCallId, task, false)
      const created = taskId(fieldsOf(record?.["task"])?.["id"])
      this.#taskResult(
        call,
        toolCallId,
        failed || record?.["success"] === false,
        at,
        created,
        this.#caughtUp,
      )
      if (call.name === "TaskCreate") {
        for (const claim of this.#waitingCreates.splice(0)) this.#readStore(claim)
      }
      return
    }
    // The call's result joins the call to its child, and says nothing of the child itself.
    const start = this.#starts.get(toolCallId)
    this.#starts.delete(toolCallId)
    const agentId = textOf(record?.["agentId"])
    if (agentId !== undefined && AGENT_ID.test(agentId)) {
      this.#link(agentId, toolCallId, undefined, start)
      if (!failed && (record?.["status"] === "async_launched" || record?.["isAsync"] === true)) {
        this.#runsOn(toolCallId, agentId, true)
      }
    }
  }

  /** Records that the work of the call `toolCallId` runs on in the background as `task`. Its
   *  result goes out once this is known (`followClaudeTranscriptEvents`' `observe`), so it is
   *  drawn again only once what it reads changes. */
  #runsOn(toolCallId: string, task: string, subagent: boolean): void {
    const call: BackgroundCall = {
      drawn: undefined,
      end: undefined,
      live: this.#caughtUp,
      subagent,
      task,
    }
    call.drawn = drawnStatus(this.#backgroundStatus(call))
    rememberBoundedEntry(this.#background, toolCallId, call, RECORDS_MAX)
  }

  /** What the result of the background call `call` reads now: a subagent's as its child's own
   *  records say, other work's as its end record says, and `in_progress` before one. */
  #backgroundStatus(call: BackgroundCall): ClaudeResultStatus {
    const child = call.subagent ? this.#children.get(call.task) : undefined
    if (child !== undefined) {
      const { endedAt, state } = childState(child)
      if (state === "pending" || state === "running") return { status: "in_progress" }
      return endedAt === undefined ? { status: state } : { endedAt, status: state }
    }
    if (call.end === undefined) return { status: call.live ? "in_progress" : "incomplete" }
    const { at, status } = call.end
    return at === undefined ? { status } : { endedAt: at, status }
  }

  /** A task notification Claude Code delivered to the session: the background work it names, by
   *  its call (`<tool-use-id>`) or its task's id (`<task-id>`), ended as `<status>` says. */
  #notification(text: string, at: number | undefined): void {
    const toolCallId = taskNotificationField(text, "tool-use-id")
    const task = taskNotificationField(text, "task-id")
    const ended = taskNotificationField(text, "status") === "completed" ? "completed" : "failed"
    const child = [...this.#children.values()].find(
      (known) => known.toolCallId === toolCallId || known.id === task,
    )
    if (child !== undefined) this.#end(child, ended, at, "notification")
    for (const [id, call] of this.#background) {
      if (call.end !== undefined || (id !== toolCallId && call.task !== task)) continue
      call.end = { at, status: ended }
      this.#backgroundChanged = true
      this.#schedule()
    }
  }

  /** What a task tool's result did to the list, the session's or a subagent's. `created` is a
   *  create's id where its row records one; elsewhere the task store's is read. */
  #taskResult(
    call: CallRecord,
    toolCallId: string,
    failed: boolean,
    at: number | undefined,
    created: string | undefined,
    live: boolean,
  ): void {
    if (failed) return
    const input = fieldsOf(call.input)
    switch (call.name) {
      case "TaskCreate": {
        const subject = input?.["subject"]
        if (typeof subject !== "string") return
        const activeForm = textOf(input?.["activeForm"])
        if (created !== undefined) {
          this.#change(
            at,
            toolCallId,
            { activeForm, content: subject, id: created, kind: "create" },
            live,
          )
          return
        }
        const description = input?.["description"]
        const claim = async (): Promise<void> => {
          await this.#followed.promise
          await this.#options.readThrough?.()
          if (this.#stopped) return
          // A create of the session's own whose result is still to be read holds one of the
          // store's tasks of its subject, and only that result says which.
          if (this.#sessionCreating(subject)) {
            this.#waitingCreates.push(claim)
            if (this.#waitingCreates.length > RECORDS_MAX) this.#waitingCreates.shift()
            return
          }
          const stored = await readClaudeTaskStore(this.#options.configDir, this.#options.sessionId)
          if (this.#stopped || stored === undefined) return
          const claimed = this.#tasks.createdIds()
          const task = stored.find(
            (candidate) =>
              !claimed.has(candidate.id) &&
              candidate.subject === subject &&
              (typeof description !== "string" || candidate.description === description),
          )
          if (task === undefined) return
          this.#change(
            at,
            toolCallId,
            { activeForm, content: subject, id: task.id, kind: "create" },
            live,
          )
        }
        this.#readStore(claim)
        return
      }
      case "TaskUpdate": {
        const id = taskId(input?.["taskId"])
        if (id === undefined) return
        this.#change(
          at,
          toolCallId,
          {
            activeForm: textOf(input?.["activeForm"]),
            content: textOf(input?.["subject"]),
            id,
            kind: "update",
            status: textOf(input?.["status"]),
          },
          live,
        )
        return
      }
      case "TodoWrite": {
        const entries = todoWriteEntries(call.input)
        if (entries !== undefined) this.#change(at, toolCallId, { entries, kind: "replace" }, live)
        return
      }
      default:
        return
    }
  }

  #change(
    at: number | undefined,
    toolCallId: string,
    change: ClaudeTaskChange,
    live: boolean,
  ): void {
    this.#tasks.add(at, toolCallId, change)
    if (!live) return
    this.#planChanged = true
    this.#schedule()
  }

  /** Runs `claim` after every store read before it. One that fails loses its own create alone. */
  #readStore(claim: () => Promise<void>): void {
    this.#storeReads = this.#storeReads.then(claim).catch((error: unknown) => {
      if (!this.#stopped) {
        this.#options.warn(
          `a subagent's task could not be read from Claude Code's task store — ${messageFor(error)}`,
        )
      }
    })
  }

  /** Whether a create of the session's own of `subject` waits for its result. */
  #sessionCreating(subject: string): boolean {
    for (const call of this.#calls.values()) {
      if (call.name === "TaskCreate" && fieldsOf(call.input)?.["subject"] === subject) return true
    }
    return false
  }

  /** The list a taken-up session pins: Claude Code's task store, where it keeps one for the
   *  session, else the fold of the transcript's updates. */
  async #restorePlan(): Promise<void> {
    const published = this.#planPublished
    const stored = this.#tasks.written
      ? undefined
      : await readClaudeTaskStore(this.#options.configDir, this.#options.sessionId)
    if (this.#stopped || published !== this.#planPublished) return
    const { plan, toolCallId } = this.#tasks.latest()
    if (stored !== undefined && (stored.length > 0 || !this.#tasks.empty)) {
      this.#options.publisher.setPlan(this.#options.framesSubject(), storedPlan(stored), toolCallId)
    } else if (!this.#tasks.empty) {
      this.#options.publisher.setPlan(this.#options.framesSubject(), plan, toolCallId)
    }
  }

  #link(
    agentId: string,
    toolCallId: string,
    agentType: string | undefined,
    start: StartRecord | undefined,
  ): Child {
    const known = this.#children.get(agentId)
    if (known !== undefined) {
      known.toolCallId = toolCallId
      known.agent ??= agentType
      return known
    }
    const child: Child = {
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
      reading: false,
      recent: [],
      seen: new Set(),
      startedAt: undefined,
      title: start?.title,
      toolCallId,
      toolCount: 0,
    }
    this.#children.set(agentId, child)
    while (this.#children.size > AGENT_STREAM_TOOL_LIMITS.subagents) {
      const evicted = agentStreamSubagentToEvict(
        [...this.#children.values()].map((known) => ({
          child: known,
          state: childState(known).state,
        })),
      )?.child
      if (evicted === undefined) break
      this.#forget(evicted)
      this.#subagentsOmitted += 1
    }
    this.#follow(child)
    this.#childrenChanged = true
    this.#schedule()
    return child
  }

  /** Lets go of `child`, keeping the end its call's background result reads. */
  #forget(child: Child): void {
    child.follower?.stop()
    this.#children.delete(child.id)
    const call = this.#background.get(child.toolCallId)
    if (call === undefined || !call.subagent || call.task !== child.id || call.end !== undefined) {
      return
    }
    const { endedAt, state } = childState(child)
    if (state !== "pending" && state !== "running") call.end = { at: endedAt, status: state }
  }

  /** Follows the child's file. The bytes it holds when the child is linked are its rows so far;
   *  a row written after them reached this process while it watched. */
  #follow(child: Child): void {
    const directory = this.#subagents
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
          this.#childrenChanged = true
          this.#schedule()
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
    if (row["type"] === "assistant" && message?.["stop_reason"] === "end_turn") {
      this.#end(child, "completed", time, "response")
    } else if (
      child.end?.source === "response" &&
      (row["type"] === "assistant" || (row["type"] === "user" && row["isMeta"] !== true))
    ) {
      // A row of the child's own after its final response: it was handed more, and runs again.
      child.end = undefined
    }
    this.#childrenChanged = true
    this.#schedule()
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
        child.recent = child.recent.map((call) =>
          call.id === toolCallId ? { ...call, status: failed ? "failed" : "completed" } : call,
        )
        const call = child.calls.get(toolCallId)
        child.calls.delete(toolCallId)
        if (call !== undefined) {
          this.#taskResult(call, toolCallId, failed, time, undefined, child.live && this.#caughtUp)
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
    this.#childrenChanged = true
    this.#schedule()
    if (source !== "response") this.#unfollow(child)
  }

  /** Reads the subagents' directory now, and again each poll while a child this process started
   *  is to be found or still runs. */
  #watchSubagents(): void {
    if (this.#stopped || this.#subagents === undefined) return
    void this.#scan()
    if (this.#poll !== undefined || !this.#watching()) return
    this.#poll = setInterval(() => void this.#scan(), this.#options.pollMs ?? SUBAGENTS_POLL_MS)
    this.#poll.unref?.()
  }

  #watching(): boolean {
    for (const start of this.#starts.values()) if (!start.restored) return true
    for (const child of this.#children.values())
      if (child.live && (child.end === undefined || child.end.source === "response")) return true
    return false
  }

  /** Links each meta file that names a subagent call of the session's to its child, and ends a
   *  child whose meta file says it `finished`. */
  async #scan(): Promise<void> {
    const directory = this.#subagents
    if (this.#scanning || this.#stopped || directory === undefined) return
    this.#scanning = true
    try {
      const names = await readdir(directory).catch(() => [] as string[])
      for (const name of names) {
        const agentId = META_FILE.exec(name)?.[1]
        const known = agentId === undefined ? undefined : this.#children.get(agentId)
        if (
          agentId === undefined ||
          (known?.end !== undefined && known.end.source !== "response")
        ) {
          continue
        }
        const named = this.#metaCalls.get(agentId)
        if (known === undefined && named !== undefined && !this.#starts.has(named)) continue
        const body = await readFile(join(directory, name), "utf8").catch(() => undefined)
        let meta: Record<string, unknown> | undefined
        try {
          meta = body === undefined ? undefined : fieldsOf(JSON.parse(body))
        } catch {
          continue
        }
        const toolCallId = textOf(meta?.["toolUseId"])
        if (this.#stopped || toolCallId === undefined) continue
        rememberBoundedEntry(this.#metaCalls, agentId, toolCallId, RECORDS_MAX)
        const start = this.#starts.get(toolCallId)
        if (known === undefined && start === undefined) continue
        const child = this.#link(agentId, toolCallId, textOf(meta?.["agentType"]), start)
        child.title ??= firstLine(meta?.["description"])
        if (meta?.["finished"] === true) this.#end(child, "completed", undefined, "meta")
      }
    } finally {
      this.#scanning = false
    }
    if (this.#poll !== undefined && !this.#watching()) {
      clearInterval(this.#poll)
      this.#poll = undefined
    }
  }

  #schedule(): void {
    if (this.#scheduled) return
    this.#scheduled = true
    queueMicrotask(() => {
      this.#scheduled = false
      this.#flush()
    })
  }

  #flush(): void {
    if (this.#stopped || !this.#caughtUp) return
    const subject = this.#options.framesSubject()
    if (this.#planChanged) {
      this.#planChanged = false
      this.#planPublished += 1
      const { plan, toolCallId } = this.#tasks.latest()
      this.#options.publisher.setPlan(subject, plan, toolCallId)
    }
    const redraw = this.#childrenChanged || this.#backgroundChanged
    if (this.#childrenChanged) {
      this.#childrenChanged = false
      this.#options.publisher.setSubagents(subject, this.#subagentList(), this.#subagentsOmitted)
    }
    if (redraw) {
      this.#backgroundChanged = false
      for (const [toolCallId, call] of this.#background) {
        const drawn = drawnStatus(this.#backgroundStatus(call))
        if (drawn === call.drawn) continue
        call.drawn = drawn
        this.#options.publisher.redrawResult(subject, toolCallId)
      }
    }
  }

  #subagentList(): AgentStreamSubagent[] {
    const { activityChars, entryChars, lineChars, outcomeChars } = AGENT_STREAM_TOOL_LIMITS
    return [...this.#children.values()].map((child) => {
      const { endedAt, state } = childState(child)
      const finished = state === "completed" || state === "failed"
      const transcript = this.#options.publisher.mintCursor(`s:${child.id}`)
      return {
        id: child.id,
        toolCallId: child.toolCallId,
        title: capAgentStreamText(child.title ?? child.agent ?? child.id, entryChars),
        ...(child.agent === undefined ? {} : { agent: capAgentStreamText(child.agent, lineChars) }),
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
              recentCalls: child.recent.map(({ id: _id, title, toolName, ...call }) => ({
                ...call,
                toolName: capAgentStreamText(toolName, lineChars),
                ...(title === undefined ? {} : { title: capAgentStreamText(title, lineChars) }),
              })),
            }),
        ...(transcript === undefined ? {} : { transcript }),
      }
    })
  }

  async #childPage(sessionID: string, rest: string): Promise<AgentStreamHistoryPage | undefined> {
    const [agentId, endText, ...extra] = rest.split(":")
    const child = agentId === undefined ? undefined : this.#children.get(agentId)
    const end = endText === undefined ? undefined : Number(endText)
    if (
      child === undefined ||
      this.#subagents === undefined ||
      extra.length > 0 ||
      (end !== undefined && !(Number.isSafeInteger(end) && end >= 0))
    ) {
      return undefined
    }
    const text = await readFile(join(this.#subagents, `agent-${child.id}.jsonl`), "utf8").catch(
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
}

// What a Claude Code session's own records say beyond its conversation's rows: the to-do list its
// task tools keep, the subagents it starts (`claude-subagents.ts`), and the bytes of the images its
// rows hold. Read from the session's transcript as the follower reads it, Claude Code's task store,
// and each subagent's files beside the transcript.
import { open } from "node:fs/promises"
import {
  type AgentStreamHistoryPage,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  agentStreamSubagentEnded,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import type { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { rememberBoundedEntry } from "./bounded-set"
import {
  type CallRecord,
  type ClaudeSubagentState,
  ClaudeSubagents,
  RECORDS_MAX,
  timeOf,
} from "./claude-subagents"
import {
  type ClaudeTaskChange,
  ClaudeTaskList,
  readClaudeTaskStore,
  storedPlan,
  taskId,
} from "./claude-task-list"
import {
  taskNotificationField,
  taskNotificationWaits,
  taskNotificationWatchEnd,
  transcriptTaskNotification,
} from "./claude-task-notifications"
import {
  CLAUDE_MONITOR_TOOL,
  claudeResultView,
  fieldsOf,
  imageSource,
  isClaudeSubagentTool,
  stringOf,
  todoWriteEntries,
} from "./claude-tool-kinds"

/** Where a row of the session's transcript is, in bytes. */
export interface ClaudeRowAt {
  readonly start: number
  readonly length: number
}

/** How a call's work that runs on in the background ended, and when. */
interface BackgroundEnd {
  readonly status: "completed" | "failed" | "incomplete"
  readonly at: number | undefined
}

/**
 * A call whose result says its work runs on in the background: a command's background task
 * (`toolUseResult.backgroundTaskId`) or a `Monitor`'s watch (`toolUseResult.taskId`), which its
 * task notification ends, or a subagent Claude Code launched to run on (`status:
 * "async_launched"`, `isAsync`), which ends as its child's own records say, also once the records
 * let go of the child (`ClaudeSubagents`' `callStatus`). A subagent's own call whose result says
 * its work runs on is one too (`ClaudeSubagents`' `runsOn`), which a notice among the subagent's
 * own rows ends. Its result reads `in_progress` until then.
 */
interface BackgroundCall {
  /** The id the work's task notification names it by: the background task's, or the child's;
   *  undefined for a subagent's call whose result's words named none. */
  readonly task: string | undefined
  readonly subagent: boolean
  /** The subagent whose own call it is, among whose rows its notice comes; undefined for the
   *  session's. */
  readonly agent: string | undefined
  /** A `Monitor`'s watch, which Claude Code can end with a notice that holds no status
   *  (`taskNotificationWatchEnd`). */
  readonly watch: boolean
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
 * Its subagents are `ClaudeSubagents`'.
 *
 * A call whose work runs on in the background (`BackgroundCall`) reads `in_progress` until the
 * record of that work's end, and its result is drawn again whenever what it reads changes.
 */
export class ClaudeSessionRecords {
  readonly #options: ClaudeSessionRecordsOptions
  readonly #calls = new Map<string, CallRecord>()
  readonly #subagents: ClaudeSubagents
  readonly #resultViews = new Map<string, AgentStreamToolResultView>()
  readonly #imageRows = new Map<string, ClaudeRowAt>()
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
  #caughtUp = false
  #stopped = false
  #scheduled = false
  #planChanged = false
  #childrenChanged = false
  #backgroundChanged = false
  /** How many times a live change has published the list, which a restore's store read that
   *  started before one of them must not undo. */
  #planPublished = 0

  constructor(options: ClaudeSessionRecordsOptions) {
    this.#options = options
    this.#subagents = new ClaudeSubagents({
      changed: () => {
        this.#childrenChanged = true
        this.#schedule()
      },
      forgot: (toolCallId, id, stood) => this.#forgot(toolCallId, id, stood),
      ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
      callStatus: (toolCallId) => this.resultStatus(toolCallId)?.status,
      notice: (agent, text, at) => this.#notification(text, at, agent),
      publisher: options.publisher,
      runsOn: (agent, toolCallId, { task, watch }, live) =>
        this.#runsOn(toolCallId, { agent, live, subagent: false, task, watch }),
      sessionId: options.sessionId,
      taskResult: (call, toolCallId, failed, at, live) =>
        this.#taskResult(call, toolCallId, failed, at, undefined, live),
      warn: options.warn,
      working: (agent) => this.#working(agent),
    })
  }

  /** The follower found the session's transcript at `path`: its subagents' files are beside it. */
  transcript(path: string): void {
    if (this.#stopped) return
    this.#transcript = path
    this.#subagents.transcript(path)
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
        if (isClaudeSubagentTool(name)) this.#subagents.started(id, input)
      }
      return
    }
    const notification = transcriptTaskNotification(row)
    if (notification !== undefined) {
      this.#notification(notification, time)
      return
    }
    if (row["type"] !== "user" || !Array.isArray(content)) return
    const uuid = stringOf(row["uuid"])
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
    this.#subagents.caughtUp()
  }

  /** The session's process ended: a child or other background work with no end record reads
   *  `incomplete`. */
  ended(): void {
    if (this.#stopped) return
    if (this.#subagents.ended()) this.#childrenChanged = true
    for (const call of this.#background.values()) {
      if (call.end === undefined) {
        call.end = { at: undefined, status: "incomplete" }
        this.#backgroundChanged = true
        if (call.agent !== undefined) this.#childrenChanged = true
      }
    }
    this.#flush()
  }

  stop(): void {
    this.#stopped = true
    this.#followed.resolve()
    this.#subagents.stop()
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
    return call === undefined ? undefined : this.#backgroundStatus(toolCallId, call)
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
    return body.startsWith("s:") ? this.#subagents.page(sessionID, body.slice(2)) : undefined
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
      const watch = call.name === CLAUDE_MONITOR_TOOL
      const task = failed ? undefined : stringOf(record?.[watch ? "taskId" : "backgroundTaskId"])
      if (task !== undefined) {
        this.#runsOn(toolCallId, {
          agent: undefined,
          live: this.#caughtUp,
          subagent: false,
          task,
          watch,
        })
      }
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
    const child = this.#subagents.result(toolCallId, record?.["agentId"])
    if (
      child !== undefined &&
      !failed &&
      (record?.["status"] === "async_launched" || record?.["isAsync"] === true)
    ) {
      this.#runsOn(toolCallId, {
        agent: undefined,
        live: this.#caughtUp,
        subagent: true,
        task: child,
        watch: false,
      })
    }
  }

  /** Records that the work of the call `toolCallId` runs on in the background (`work`). Its
   *  result goes out once this is known (`followClaudeTranscriptEvents`' `observe`), so it is
   *  drawn again only once what it reads changes. */
  #runsOn(
    toolCallId: string,
    work: Pick<BackgroundCall, "agent" | "live" | "subagent" | "task" | "watch">,
  ): void {
    const call: BackgroundCall = { ...work, drawn: undefined, end: undefined }
    call.drawn = drawnStatus(this.#backgroundStatus(toolCallId, call))
    rememberBoundedEntry(this.#background, toolCallId, call, RECORDS_MAX)
  }

  /** Whether background work of the subagent `agent`'s own runs on: a call of its own whose
   *  result this process watched and whose end no record holds. */
  #working(agent: string): boolean {
    for (const call of this.#background.values()) {
      if (call.agent === agent && call.live && call.end === undefined) return true
    }
    return false
  }

  /** What the result of the background call `toolCallId` reads now: a subagent's as its child's
   *  own records say, or, once the records let go of the child, as the end they kept of it; other
   *  work's as its end record says; and `in_progress` before one. */
  #backgroundStatus(toolCallId: string, call: BackgroundCall): ClaudeResultStatus {
    const status = call.subagent ? this.#subagents.callStatus(toolCallId) : undefined
    if (status !== undefined) {
      if (status === "in_progress") return { status }
      const child = call.task === undefined ? undefined : this.#subagents.state(call.task)
      const endedAt = child === undefined ? call.end?.at : child.endedAt
      return endedAt === undefined ? { status } : { endedAt, status }
    }
    if (call.end === undefined) return { status: call.live ? "in_progress" : "incomplete" }
    const { at, status: ended } = call.end
    return at === undefined ? { status: ended } : { endedAt: at, status: ended }
  }

  /** The child `id` of the call `toolCallId` is let go of: its call's background result keeps the
   *  end it had, whose time the records' `callStatus` does not say. */
  #forgot(toolCallId: string, id: string, { endedAt, state }: ClaudeSubagentState): void {
    const call = this.#background.get(toolCallId)
    if (call === undefined || !call.subagent || call.task !== id || call.end !== undefined) return
    if (agentStreamSubagentEnded(state)) call.end = { at: endedAt, status: state }
  }

  /**
   * A task notification Claude Code delivered to the session, or, as a row of its own, to its
   * subagent `agent`: the background work of that one's own it names, by its call
   * (`<tool-use-id>`) or its task's id (`<task-id>`), ended as `<status>` says. A notice with no
   * status is an event of work that runs on, but where it says Claude Code ended a watch itself
   * (`taskNotificationWatchEnd`). A subagent's notification that it completed ends its child as
   * `ClaudeSubagents`' `notified` says, and the call that started a child the records keep reads
   * as that child; one whose child they let go of reads as the end they keep of it, at the time of
   * the notification, where only its words say whether the child waits on work of its own
   * (`taskNotificationWaits`).
   */
  #notification(text: string, at: number | undefined, agent?: string): void {
    const toolCallId = taskNotificationField(text, "tool-use-id")
    const task = taskNotificationField(text, "task-id")
    const status = taskNotificationField(text, "status")
    const ended = status === undefined ? undefined : status === "completed" ? "completed" : "failed"
    const waits = taskNotificationWaits(text)
    if (agent === undefined && ended !== undefined) {
      this.#subagents.notified(toolCallId, task, ended, at, waits)
    }
    for (const [id, call] of this.#background) {
      if (call.end !== undefined || call.agent !== agent) continue
      if (id !== toolCallId && (task === undefined || call.task !== task)) continue
      const end = ended ?? (call.watch ? taskNotificationWatchEnd(text) : undefined)
      if (end === undefined) continue
      if (
        call.subagent &&
        ((call.task !== undefined && this.#subagents.state(call.task) !== undefined) ||
          (end === "completed" && waits))
      ) {
        continue
      }
      call.end = { at, status: end }
      this.#backgroundChanged = true
      if (call.agent !== undefined) this.#childrenChanged = true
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
        const activeForm = stringOf(input?.["activeForm"])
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
            activeForm: stringOf(input?.["activeForm"]),
            content: stringOf(input?.["subject"]),
            id,
            kind: "update",
            status: stringOf(input?.["status"]),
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
      this.#options.publisher.setSubagents(
        subject,
        this.#subagents.list(),
        this.#subagents.omitted,
        this.#subagents.runningOmitted,
      )
    }
    if (redraw) {
      this.#backgroundChanged = false
      for (const [toolCallId, call] of this.#background) {
        const drawn = drawnStatus(this.#backgroundStatus(toolCallId, call))
        if (drawn === call.drawn) continue
        call.drawn = drawn
        this.#options.publisher.redrawResult(subject, toolCallId)
      }
    }
  }
}

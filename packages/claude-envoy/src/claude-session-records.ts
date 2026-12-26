import {
  type AgentStreamHistoryPage,
  type AgentStreamPlan,
  type AgentStreamStartedChild,
  type AgentStreamToolResultView,
  agentStreamPlanDone,
  agentStreamPlanUpdate,
  agentStreamSubagentPinned,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import type { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { AgentWork, type AgentWorkEnd, type AgentWorkResult } from "@legion/pi-shared/agent-work"
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
import {
  type CallRecord,
  type ClaudeChild,
  type ClaudeNoticeRow,
  ClaudeSubagents,
  RECORDS_MAX,
} from "./claude-subagents"
import {
  type ClaudeTaskChange,
  ClaudeTaskList,
  readClaudeTaskStore,
  storedPlan,
  taskId,
} from "./claude-task-list"
import {
  taskNotificationEvent,
  taskNotificationField,
  taskNotificationWaits,
  taskNotificationWatchEnd,
  transcriptTaskNotification,
} from "./claude-task-notifications"
import {
  CLAUDE_MONITOR_TOOL,
  claudeResultView,
  claudeToolKind,
  fieldsOf,
  holdsImage,
  imageSource,
  isClaudeSubagentTool,
  readClaudeImageLocator,
  stringOf,
  todoWriteEntries,
} from "./claude-tool-kinds"
import { claudeTurnEnds, claudeTurnStarts } from "./claude-transcript-events"
import { type FileLine, fileLineAt, type LineAt, readFileLine } from "./file-lines"
import { timeOf, when } from "./record-times"

interface Job {
  readonly owner: string | undefined
  readonly watch: boolean
}

export interface ClaudeSessionRecordsOptions {
  readonly configDir: string
  readonly sessionId: string
  readonly framesSubject: () => string
  readonly publisher: Pick<
    AgentStreamPublisher,
    | "adapterPage"
    | "mintCursor"
    | "redrawCall"
    | "redrawResult"
    | "reviseEvent"
    | "setPlan"
    | "setSubagents"
  >
  readonly warn: (text: string) => void
  readonly readThrough?: () => Promise<void> | undefined
  readonly pollMs?: number
  readonly processStarted?: number
}

function notifiedEnd(status: string): AgentWorkEnd {
  if (status === "completed") return "completed"
  return status === "killed" || status === "stopped" ? "incomplete" : "failed"
}

function readsTasks(name: string): boolean {
  return name === "TaskList" || name === "TaskGet"
}

function taskChange(name: string, input: unknown, created: string): ClaudeTaskChange | undefined {
  const fields = fieldsOf(input)
  switch (name) {
    case "TaskCreate": {
      const subject = fields?.["subject"]
      if (typeof subject !== "string") return undefined
      return {
        activeForm: stringOf(fields?.["activeForm"]),
        content: subject,
        id: created,
        kind: "create",
      }
    }
    case "TaskUpdate": {
      const id = taskId(fields?.["taskId"])
      if (id === undefined) return undefined
      return {
        activeForm: stringOf(fields?.["activeForm"]),
        content: stringOf(fields?.["subject"]),
        id,
        kind: "update",
        status: stringOf(fields?.["status"]),
      }
    }
    case "TodoWrite": {
      const entries = todoWriteEntries(input)
      return entries === undefined ? undefined : { entries, kind: "replace" }
    }
    default:
      return undefined
  }
}

function rowOf(bytes: Uint8Array | undefined): Record<string, unknown> | undefined {
  if (bytes === undefined) return undefined
  try {
    return fieldsOf(JSON.parse(new TextDecoder().decode(bytes)))
  } catch {
    return undefined
  }
}

export class ClaudeSessionRecords {
  readonly #options: ClaudeSessionRecordsOptions
  readonly #calls = new Map<string, CallRecord>()
  readonly #callStarts = new Map<string, number>()
  readonly #resultEnds = new Map<string, number>()
  readonly #work: AgentWork<ClaudeChild>
  readonly #subagents: ClaudeSubagents
  readonly #resultViews = new Map<string, AgentStreamToolResultView>()
  readonly #imageRows = new Map<string, FileLine>()
  readonly #tasks = new ClaudeTaskList()
  #storeReads: Promise<void> = Promise.resolve()
  readonly #waitingCreates: (() => Promise<void>)[] = []
  readonly #jobs = new Map<string, Job>()
  readonly #taskCalls = new Map<string, string>()
  readonly #followed = Promise.withResolvers<void>()
  #transcript: string | undefined
  #caughtUp = false
  #stopped = false
  #scheduled = false
  #planChanged = false
  #planTurned = false
  #pinnedPlan:
    | { readonly plan: AgentStreamPlan; readonly toolCallId: string | undefined }
    | undefined
  #childrenChanged = false
  #planPublished = 0
  #turnStartedAt: number | undefined
  #turnOpen = false
  readonly #startedDrawn = new Map<string, string>()
  readonly #namedNotices = new Map<string, ClaudeNoticeRow>()

  constructor(options: ClaudeSessionRecordsOptions) {
    this.#options = options
    this.#work = new AgentWork<ClaudeChild>({
      callsMoved: (toolCallIds) => this.#callsMoved(toolCallIds),
      forget: (id, child, pastLimit) => this.#subagents.forget(id, child, pastLimit),
      resumed: (id, toolCallId) => this.#subagents.tookNextRun(id, toolCallId),
      turnStartedAt: () => this.#turnStartedAt,
    })
    this.#subagents = new ClaudeSubagents({
      callResult: (call, toolCallId, failed, at, live) => {
        this.#taskStopped(call, failed, at)
        this.#taskResult(call, toolCallId, failed, false, at, undefined, live)
      },
      changed: () => {
        this.#childrenChanged = true
        this.#schedule()
      },
      jobStarted: (agent, toolCallId, { task, watch }, at) =>
        this.#jobStarted(toolCallId, { at, owner: agent, task, watch }),
      named: (row) => {
        rememberBoundedEntry(this.#namedNotices, row.uuid, row, RECORDS_MAX)
        this.#schedule()
      },
      notice: (text, at) => this.#notification(text, at),
      ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
      publisher: options.publisher,
      sessionId: options.sessionId,
      warn: options.warn,
      work: this.#work,
    })
    if (options.processStarted !== undefined) this.#work.processGone(options.processStarted - 1)
  }

  transcript(path: string): void {
    if (this.#stopped) return
    this.#transcript = path
    this.#subagents.transcript(path)
  }

  row(row: Record<string, unknown>, at: LineAt): void {
    if (
      this.#stopped ||
      row["sessionId"] !== this.#options.sessionId ||
      row["isSidechain"] === true ||
      row["agentId"] !== undefined
    ) {
      return
    }
    const time = timeOf(row["timestamp"])
    if (claudeTurnStarts(row)) {
      if (!this.#turnOpen) this.#turnStarted(time)
      this.#turnOpen = true
    } else if (row["type"] === "assistant" || claudeTurnEnds(row)) {
      this.#turnOpen = false
    }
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
        if (time !== undefined) {
          rememberBoundedEntry(this.#callStarts, id, time, RECORDS_MAX)
          if (this.#caughtUp) this.#options.publisher.redrawCall(this.#options.framesSubject(), id)
        }
        if (isClaudeSubagentTool(name)) this.#subagents.started(id, input, time)
      }
      return
    }
    const uuid = stringOf(row["uuid"])
    const notification = transcriptTaskNotification(row)
    if (notification !== undefined) {
      this.#notification(notification, time, uuid)
      return
    }
    if (row["type"] !== "user" || !Array.isArray(content)) return
    if (uuid !== undefined && holdsImage(content)) {
      rememberBoundedEntry(this.#imageRows, uuid, fileLineAt(at.body, at.start), RECORDS_MAX)
    }
    const results = content.flatMap((value) => {
      const block = fieldsOf(value)
      const id = block?.["tool_use_id"]
      return block?.["type"] === "tool_result" && typeof id === "string"
        ? [{ failed: block["is_error"] === true, id }]
        : []
    })
    const record = results.length === 1 ? row["toolUseResult"] : undefined
    for (const { failed, id } of results) {
      if (time !== undefined) rememberBoundedEntry(this.#resultEnds, id, time, RECORDS_MAX)
      this.#result(id, failed, record, time)
    }
  }

  caughtUp(): void {
    if (this.#stopped || this.#caughtUp) return
    this.#caughtUp = true
    this.#followed.resolve()
    void this.#restorePlan()
    this.#childrenChanged = true
    this.#schedule()
    this.#subagents.caughtUp()
  }

  ended(at: number): void {
    if (this.#stopped) return
    if (this.#work.processGone(at)) this.#childrenChanged = true
    this.#flush()
  }

  stop(): void {
    this.#stopped = true
    this.#followed.resolve()
    this.#subagents.stop()
  }

  resultView(toolCallId: string): AgentStreamToolResultView | undefined {
    return this.#resultViews.get(toolCallId)
  }

  callStartedAt(toolCallId: string): number | undefined {
    return this.#callStarts.get(toolCallId)
  }

  resultEndedAt(toolCallId: string): number | undefined {
    return this.#resultEnds.get(toolCallId)
  }

  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult {
    return this.#work.result(toolCallId, own)
  }

  startedChild(id: string): AgentStreamStartedChild | undefined {
    return this.#subagents.startedChild(id)
  }

  noticeChildren(text: string): readonly string[] | undefined {
    const child = this.#subagents.childNamed(
      taskNotificationField(text, "tool-use-id"),
      taskNotificationField(text, "task-id"),
    )
    return child === undefined ? undefined : [child]
  }

  planView(
    toolCallId: string,
    call?: { readonly name: string; readonly input: unknown },
  ): AgentStreamToolResultView | undefined {
    const read =
      this.#tasks.readList(toolCallId) ??
      (call !== undefined && readsTasks(call.name) ? this.#tasks.latest().plan : undefined)
    if (read !== undefined) return { kind: "plan", plan: read }
    const drawn =
      call?.name === "TodoWrite" ? taskChange(call.name, call.input, toolCallId) : undefined
    const update =
      this.#tasks.update(toolCallId) ??
      (drawn === undefined ? undefined : this.#tasks.preview(toolCallId, drawn))
    return update === undefined ? undefined : agentStreamPlanUpdate(update.previous, update.plan)
  }

  async answerCursor(sessionID: string, body: string): Promise<AgentStreamHistoryPage | undefined> {
    return body.startsWith("s:") ? this.#subagents.page(sessionID, body.slice(2)) : undefined
  }

  async imageData(locator: string): Promise<string | undefined> {
    const named = readClaudeImageLocator(locator)
    if (named === undefined) return undefined
    const { index, row: at, toolCallId } = named
    let bytes: Uint8Array | undefined
    if (at.agentId === undefined) {
      const line = this.#imageRows.get(at.uuid)
      if (line !== undefined && this.#transcript !== undefined) {
        bytes = await readFileLine(this.#transcript, line)
      }
    } else {
      const found = await this.#subagents.imageRow(at.agentId, at.uuid)
      if (found !== undefined) bytes = await readFileLine(found.path, found.line)
    }
    const row = rowOf(bytes)
    if (row?.["uuid"] !== at.uuid) return undefined
    const content = fieldsOf(row["message"])?.["content"]
    const holder =
      toolCallId === undefined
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
    if (isClaudeSubagentTool(call.name)) {
      this.#subagents.result(toolCallId, toolUseResult, failed, at)
      this.#drawnStarted(toolCallId)
      return
    }
    const record = fieldsOf(toolUseResult)
    const watch = call.name === CLAUDE_MONITOR_TOOL
    const task = failed ? undefined : stringOf(record?.[watch ? "taskId" : "backgroundTaskId"])
    if (task !== undefined) this.#jobStarted(toolCallId, { at, owner: undefined, task, watch })
    this.#taskStopped(call, failed, at, record)
    if (call.name === "SendMessage" && !failed) {
      this.#subagents.resumed(record?.["resumedAgentId"], toolCallId, at)
    }
    const created = taskId(fieldsOf(record?.["task"])?.["id"])
    this.#taskResult(
      call,
      toolCallId,
      failed,
      record?.["success"] === false,
      at,
      created,
      this.#caughtUp,
    )
    if (call.name === "TaskCreate") {
      for (const claim of this.#waitingCreates.splice(0)) this.#readStore(claim)
    }
  }

  #startedOf(toolCallId: string): string | undefined {
    const view = this.#resultViews.get(toolCallId)
    if (view?.kind !== "subagent") return undefined
    return JSON.stringify(view.children.map((id) => this.#subagents.startedChild(id)))
  }

  #drawnStarted(toolCallId: string): void {
    const started = this.#startedOf(toolCallId)
    if (started !== undefined) {
      rememberBoundedEntry(this.#startedDrawn, toolCallId, started, RECORDS_MAX)
    }
  }

  #jobStarted(
    toolCallId: string,
    start: Job & { readonly at: number | undefined; readonly task: string | undefined },
  ): void {
    const { at, owner, task, watch } = start
    rememberBoundedEntry(this.#jobs, toolCallId, { owner, watch }, RECORDS_MAX)
    if (task !== undefined) rememberBoundedEntry(this.#taskCalls, task, toolCallId, RECORDS_MAX)
    this.#work.jobStarted(toolCallId, toolCallId, {
      ...when(at),
      ...(owner === undefined ? {} : { owner }),
    })
  }

  #taskStopped(
    call: CallRecord,
    failed: boolean,
    at: number | undefined,
    record?: Record<string, unknown>,
  ): void {
    if (call.name !== "TaskStop") return
    const task = stringOf(fieldsOf(call.input)?.["task_id"])
    if (task === undefined) return
    if (record?.["task_type"] === "local_agent" && this.#subagents.stopped(task, at)) return
    const job = failed ? undefined : this.#taskCalls.get(task)
    if (job !== undefined) this.#work.ended(job, { state: "incomplete", ...when(at) })
  }

  #notification(text: string, at: number | undefined, uuid?: string): void {
    const toolCallId = taskNotificationField(text, "tool-use-id")
    const task = taskNotificationField(text, "task-id")
    const status = taskNotificationField(text, "status")
    const ended = status === undefined ? undefined : notifiedEnd(status)
    const waits = ended === "completed" && taskNotificationWaits(text)
    const row = uuid === undefined ? undefined : { at, text, uuid }
    if (ended !== undefined) this.#subagents.notified(toolCallId, task, ended, at, waits, row)
    if (row !== undefined && this.noticeChildren(text) !== undefined) {
      rememberBoundedEntry(this.#namedNotices, row.uuid, row, RECORDS_MAX)
      this.#schedule()
    }
    const job =
      toolCallId !== undefined && this.#jobs.has(toolCallId)
        ? toolCallId
        : task === undefined
          ? undefined
          : this.#taskCalls.get(task)
    if (job === undefined) return
    if (waits) {
      this.#work.running(job, at)
      return
    }
    const end =
      ended ?? (this.#jobs.get(job)?.watch === true ? taskNotificationWatchEnd(text) : undefined)
    if (end !== undefined) this.#work.ended(job, { state: end, ...when(at) })
  }

  #callsMoved(toolCallIds: readonly string[]): void {
    if (this.#stopped) return
    const subject = this.#options.framesSubject()
    for (const toolCallId of toolCallIds) {
      this.#options.publisher.redrawResult(subject, toolCallId)
      this.#drawnStarted(toolCallId)
      if (this.#jobs.get(toolCallId)?.owner !== undefined) this.#childrenChanged = true
    }
    if (this.#childrenChanged) this.#schedule()
  }

  #taskResult(
    call: CallRecord,
    toolCallId: string,
    failed: boolean,
    refused: boolean,
    at: number | undefined,
    created: string | undefined,
    live: boolean,
  ): void {
    if (failed || claudeToolKind(call.name) !== "plan") return
    if (refused || readsTasks(call.name)) {
      this.#tasks.read(at, toolCallId)
      if (live) this.#options.publisher.redrawResult(this.#options.framesSubject(), toolCallId)
      return
    }
    const input = fieldsOf(call.input)
    if (call.name !== "TaskCreate" || created !== undefined) {
      const change = taskChange(call.name, call.input, created ?? "")
      if (change !== undefined) this.#change(at, toolCallId, change, live)
      return
    }
    const subject = input?.["subject"]
    if (typeof subject !== "string") return
    const description = input?.["description"]
    const claim = async (): Promise<void> => {
      await this.#followed.promise
      await this.#options.readThrough?.()
      if (this.#stopped) return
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
      const change = task === undefined ? undefined : taskChange(call.name, call.input, task.id)
      if (change !== undefined) this.#change(at, toolCallId, change, live)
    }
    this.#readStore(claim)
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

  #readStore(claim: () => Promise<void>): void {
    this.#storeReads = this.#storeReads.then(claim).catch((error: unknown) => {
      if (!this.#stopped) {
        this.#options.warn(
          `a subagent's task could not be read from Claude Code's task store — ${messageFor(error)}`,
        )
      }
    })
  }

  #sessionCreating(subject: string): boolean {
    for (const call of this.#calls.values()) {
      if (call.name === "TaskCreate" && fieldsOf(call.input)?.["subject"] === subject) return true
    }
    return false
  }

  async #restorePlan(): Promise<void> {
    const published = this.#planPublished
    const stored = this.#tasks.written
      ? undefined
      : await readClaudeTaskStore(this.#options.configDir, this.#options.sessionId)
    if (this.#stopped || published !== this.#planPublished) return
    const { plan, toolCallId } = this.#tasks.latest()
    if (stored !== undefined && (stored.length > 0 || !this.#tasks.empty)) {
      this.#setPlan(storedPlan(stored), toolCallId)
    } else if (!this.#tasks.empty) {
      this.#setPlan(plan, toolCallId)
    }
  }

  #setPlan(plan: AgentStreamPlan, toolCallId: string | undefined): void {
    this.#pinnedPlan = { plan, toolCallId }
    const updatedAt = this.#tasks.updatedAt
    const left =
      this.#turnStartedAt !== undefined &&
      updatedAt !== undefined &&
      updatedAt < this.#turnStartedAt &&
      agentStreamPlanDone(plan)
    this.#options.publisher.setPlan(
      this.#options.framesSubject(),
      left ? { entries: [] } : plan,
      left ? undefined : toolCallId,
    )
  }

  #turnStarted(at: number | undefined): void {
    if (at === undefined) return
    this.#turnStartedAt = at
    const pinned = this.#pinnedPlan
    if (this.#caughtUp && pinned !== undefined && agentStreamPlanDone(pinned.plan)) {
      this.#planTurned = true
    }
    this.#childrenChanged = true
    this.#schedule()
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
      this.#setPlan(plan, toolCallId)
    } else if (this.#planTurned && this.#pinnedPlan !== undefined) {
      this.#setPlan(this.#pinnedPlan.plan, this.#pinnedPlan.toolCallId)
    }
    this.#planTurned = false
    if (this.#childrenChanged) {
      this.#childrenChanged = false
      for (const toolCallId of this.#resultViews.keys()) {
        const started = this.#startedOf(toolCallId)
        if (started === undefined || this.#startedDrawn.get(toolCallId) === started) continue
        rememberBoundedEntry(this.#startedDrawn, toolCallId, started, RECORDS_MAX)
        this.#options.publisher.redrawResult(subject, toolCallId)
      }
      this.#options.publisher.setSubagents(
        subject,
        this.#subagents
          .list()
          .filter((child) => agentStreamSubagentPinned(child, this.#turnStartedAt)),
        this.#work.omitted,
        this.#work.runningOmitted,
      )
    }
    for (const { at, text, uuid } of this.#namedNotices.values()) {
      const event = taskNotificationEvent(uuid, at, text, (notice) => this.noticeChildren(notice))
      this.#options.publisher.reviseEvent(subject, uuid, event)
    }
    this.#namedNotices.clear()
  }
}

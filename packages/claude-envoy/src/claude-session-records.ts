// What a Claude Code session's own records say beyond its conversation's rows: the to-do list its
// task tools keep, the subagents it starts (`claude-subagents.ts`), the background work its calls
// start and end, and the bytes of the images its rows hold. Read from the session's transcript as
// the follower reads it, Claude Code's task store, and each subagent's files beside the transcript.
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

/**
 * Background work that is no child, which a call started: a command's background task, a
 * `Monitor`'s watch, or a subagent a child's own call launched to run on whose result's words name
 * no agent. The session's work keeps it as a job under the call's own id.
 */
interface Job {
  /** The child whose own call started it, whose end ends it too; undefined for the session's. */
  readonly owner: string | undefined
  /** A `Monitor`'s watch, which Claude Code can end with a notice that holds no status
   *  (`taskNotificationWatchEnd`). */
  readonly watch: boolean
}

export interface ClaudeSessionRecordsOptions {
  readonly configDir: string
  /** Claude Code's own id of the session, which names its transcript and its task store. */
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
  /** Reads the session's transcript through to its end, so every row of the session's written
   *  before a subagent's row is read before that row's task is looked up in the store. */
  readonly readThrough?: () => Promise<void> | undefined
  readonly pollMs?: number
  /** When the Claude Code process the session runs in started (`processStartedAt`): a record
   *  dated before it is of an earlier process, which ended by then, so work it starts ends with
   *  that process, as incomplete, and only a record of how it ended, or one written since that
   *  says it runs, changes that. Undefined where the start cannot be read. */
  readonly processStarted?: number
}

/** How a task notification's `<status>` ended its task: `completed`; `incomplete` for a task
 *  stopped (`killed`, `stopped`), by another agent or a person, which says nothing of how its work
 *  went; else `failed`. */
function notifiedEnd(status: string): AgentWorkEnd {
  if (status === "completed") return "completed"
  return status === "killed" || status === "stopped" ? "incomplete" : "failed"
}

/** Whether a call of the task tool `name` reads the list and changes nothing. */
function readsTasks(name: string): boolean {
  return name === "TaskList" || name === "TaskGet"
}

/** What a call of the task tool `name` with `input` does to the list, a create taking the id
 *  `created`; undefined for any other call, and for arguments that name no change. */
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

/** The row the line `bytes` holds, or undefined where they hold none. */
function rowOf(bytes: Uint8Array | undefined): Record<string, unknown> | undefined {
  if (bytes === undefined) return undefined
  try {
    return fieldsOf(JSON.parse(new TextDecoder().decode(bytes)))
  } catch {
    return undefined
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
 * `toolUseResult.task.id`; a subagent's successful results carry no `toolUseResult`, so its
 * create's id is the one Claude Code's task store gives the task it created. A taken-up session's
 * list is the store's, where Claude Code keeps one for it, and the fold's elsewhere (`TodoWrite`).
 *
 * The session's work, its subagents (`ClaudeSubagents`) and its background jobs, is an
 * `AgentWork`, which alone derives each child's state and the status of each call that started
 * work. These records only map Claude Code's records onto its events. A job starts with the result
 * of its call: in the session's rows the result's record names its task (`backgroundTaskId` for a
 * `Bash`, `taskId` for a `Monitor`), and in a subagent's rows, whose successful results carry no
 * record, the words of the result do (`ClaudeSubagents`' `jobStarted`). It ends with its task
 * notification, with a `TaskStop` call that names its task and has a result that is no error,
 * with the end of the child that started it, or with the end of the session's process. A task
 * notification is read only from the rows Claude Code hands it to the session or a subagent in,
 * never from the queue's `enqueue` row, which a prompt a person types while a turn runs is
 * written in too. A call whose work moved is drawn again (`callsMoved`).
 */
export class ClaudeSessionRecords {
  readonly #options: ClaudeSessionRecordsOptions
  readonly #calls = new Map<string, CallRecord>()
  /** When each call started, the time of the row that holds its `tool_use` block, its newest
   *  `RECORDS_MAX`: a live call's step reports its parts before Claude Code writes the row that
   *  dates the call. */
  readonly #callStarts = new Map<string, number>()
  /** When each result of the session's own came, its row's own time, its newest `RECORDS_MAX`: the
   *  mod reports a live result at the time it handled the row, after Claude Code stamped it. The
   *  follower hands the row here before it places the row, so a result that waits for its place
   *  goes out with this end, and one that went out before its row was read is drawn again where
   *  its row moves it (`AgentStreamPublisher.reposition`). */
  readonly #resultEnds = new Map<string, number>()
  readonly #work: AgentWork<ClaudeChild>
  readonly #subagents: ClaudeSubagents
  readonly #resultViews = new Map<string, AgentStreamToolResultView>()
  /** Where each row of the session's transcript that holds a picture is, by the row's uuid, its
   *  newest `RECORDS_MAX`, so a picture is read again from its row alone (`readFileLine`). */
  readonly #imageRows = new Map<string, FileLine>()
  readonly #tasks = new ClaudeTaskList()
  /** The store reads a subagent's creates wait on, one after another, so two creates of one
   *  subject never take one task. */
  #storeReads: Promise<void> = Promise.resolve()
  /** A subagent's creates whose subject a create of the session's own still waits for its result
   *  with, each read again once a result of the session's creates is read. */
  readonly #waitingCreates: (() => Promise<void>)[] = []
  /** The jobs of the session's work, by the call that started each. */
  readonly #jobs = new Map<string, Job>()
  /** The call whose job each task's id names, for a record that names the task alone. */
  readonly #taskCalls = new Map<string, string>()
  readonly #followed = Promise.withResolvers<void>()
  #transcript: string | undefined
  #caughtUp = false
  #stopped = false
  #scheduled = false
  #planChanged = false
  /** A turn started since the list was last pinned, so the list the frame pins is pinned again,
   *  as a done one leaves at the turn's start (`#setPlan`). */
  #planTurned = false
  /** The list the `plan` frame was last handed to pin and the call of its newest update, a
   *  taken-up session's store list or the fold's, which a turn's start pins again. */
  #pinnedPlan:
    | { readonly plan: AgentStreamPlan; readonly toolCallId: string | undefined }
    | undefined
  #childrenChanged = false
  /** How many times a live change has published the list, which a restore's store read that
   *  started before one of them must not undo. */
  #planPublished = 0
  /** When the session's newest turn started, the time of its first prompt's row: the frames hold
   *  no done list it found and no child an earlier turn ended (`#setPlan`,
   *  `agentStreamSubagentPinned`). */
  #turnStartedAt: number | undefined
  /** Whether a prompt started a turn that no response and no row that ends a turn has followed
   *  yet: a later prompt joins that turn, as each task notification of a batch Claude Code hands
   *  an idle session does before the one reply that answers them all. */
  #turnOpen = false
  /** The child entries each result that lists children showed when it was last drawn
   *  (`#startedOf`), its newest `RECORDS_MAX`, so a change of one draws that result again. */
  readonly #startedDrawn = new Map<string, string>()
  /** The session's rows of task notifications that name a child, by the row's uuid: one read
   *  before that child was linked, which names it now (`ClaudeSubagents`' `named`), and one read
   *  with it linked, which a restore of the transcript that read the row before these records did
   *  drew naming none. Each one's event goes out again naming the child once the follower has
   *  handed the events it read over (`caughtUp`), where the ring holds it naming another. */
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

  /** The follower found the session's transcript at `path`: its subagents' files are beside it. */
  transcript(path: string): void {
    if (this.#stopped) return
    this.#transcript = path
    this.#subagents.transcript(path)
  }

  /** One row of the session's transcript, in file order, and where it is in the file. */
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
    // Claude Code writes one result to a row, and the row's record is that result's.
    const record = results.length === 1 ? row["toolUseResult"] : undefined
    for (const { failed, id } of results) {
      if (time !== undefined) rememberBoundedEntry(this.#resultEnds, id, time, RECORDS_MAX)
      this.#result(id, failed, record, time)
    }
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

  /** The session's process ended at `at`, when its events ended: its work with no end reads
   *  `incomplete`, ended then. Claude Code records no time for that end, and the records read
   *  nothing after it. */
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

  /** The view a live result's row recorded (`claudeResultView`). */
  resultView(toolCallId: string): AgentStreamToolResultView | undefined {
    return this.#resultViews.get(toolCallId)
  }

  /** When the call `toolCallId` of the session's own started, the time of the row that holds its
   *  `tool_use` block, where that row is read. */
  callStartedAt(toolCallId: string): number | undefined {
    return this.#callStarts.get(toolCallId)
  }

  /** When the result of the call `toolCallId` of the session's own came, its row's own time, where
   *  its row is read. */
  resultEndedAt(toolCallId: string): number | undefined {
    return this.#resultEnds.get(toolCallId)
  }

  /** The status and end the result of the call `toolCallId` goes out with, its own (`own`) or,
   *  where the call started work, a subagent or a job, that work's (`AgentWork`'s `result`), so a
   *  call whose child a later call resumed keeps the end of its own run. */
  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult {
    return this.#work.result(toolCallId, own)
  }

  /** The child `id` as the row of a result that lists it shows it, where the records keep it
   *  (`ClaudeSubagents.startedChild`). */
  startedChild(id: string): AgentStreamStartedChild | undefined {
    return this.#subagents.startedChild(id)
  }

  /** The children the task notification `text` is about: the child its `<task-id>` or its
   *  `<tool-use-id>` names, as the records read the notice's end of it (`ClaudeSubagents`'
   *  `notified`); undefined for a notice of no child, such as a background command's. */
  noticeChildren(text: string): readonly string[] | undefined {
    const child = this.#subagents.childNamed(
      taskNotificationField(text, "tool-use-id"),
      taskNotificationField(text, "task-id"),
    )
    return child === undefined ? undefined : [child]
  }

  /** The session's whole list right after the update the call `toolCallId` made, and what that
   *  update changed in the list before it (`agentStreamPlanUpdate`). A `TodoWrite` result drawn
   *  before its row is read, as the mod reports one, takes the update from its call (`call`), the
   *  whole new list, until the row's own update is read (`ClaudeTaskList.preview`). A task tool's
   *  update draws none until its row is read: Claude Code can refuse an update with no error
   *  (`success: false`), which only that row records and the mod's report does not carry. A call
   *  that changed nothing, a read of the list or a refused update, draws the list as it stood, with
   *  no change; a read drawn before its row is read, the list as the records hold it then. */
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

  /**
   * The answer to a cursor the session's publisher minted for these records: `s:<agentId>` and
   * `s:<agentId>:<end>`, a page of a subagent's own rows. The subagent is looked up among the ones
   * the session's records hold, so a cursor names no file of its own.
   */
  async answerCursor(sessionID: string, body: string): Promise<AgentStreamHistoryPage | undefined> {
    return body.startsWith("s:") ? this.#subagents.page(sessionID, body.slice(2)) : undefined
  }

  /** The base64 bytes of the image `claudeImages` listed as `locator` (`readClaudeImageLocator`),
   *  read again from the line of the row that holds it (`readFileLine`), which answers nothing
   *  where the file no longer holds the bytes that line was kept with: for a row of the session's
   *  transcript, the line the records kept as they read the row; for a row of a subagent's own
   *  file, the line a page of the subagent kept, else the line of the row of that uuid the file
   *  holds now (`ClaudeSubagents`' `imageRow`). Undefined for any other locator. */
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

  /** The child entries the result of the call `toolCallId` lists now, as its view shows them
   *  (`claudeToolDescriber`), or undefined for a result that lists no children. */
  #startedOf(toolCallId: string): string | undefined {
    const view = this.#resultViews.get(toolCallId)
    if (view?.kind !== "subagent") return undefined
    return JSON.stringify(view.children.map((id) => this.#subagents.startedChild(id)))
  }

  /** The result of the call `toolCallId` is drawn with the child entries it lists now. */
  #drawnStarted(toolCallId: string): void {
    const started = this.#startedOf(toolCallId)
    if (started !== undefined) {
      rememberBoundedEntry(this.#startedDrawn, toolCallId, started, RECORDS_MAX)
    }
  }

  /** The call `toolCallId` started a job at `at`, the session's or the child `owner`'s, which its
   *  `task` names where its result does. */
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

  /**
   * A `TaskStop` call's result, the session's or a subagent's. One that is no error stopped the job
   * the call's own `task_id` names, at the result's time, since Claude Code writes no notice of a
   * job's stop a call asked for (2.1.310). A stop says nothing of how the work went, so the job
   * ends `incomplete`, as Claude Code's `killed` does. The result's words never name the task here.
   * Where the session's own result's record (`toolUseResult`) says it stopped an agent
   * (`task_type: local_agent`) and the task is a child this session started, that child stopped,
   * as `incomplete`: Claude Code hands the session its notice of that stop only once the session's
   * running call returns. Only a stop that succeeded has such a record: Claude Code 2.1.310 writes
   * the record of a refused call as the words `Error: <message>` (binary bytes 250784626,
   * 250785242 and 250796002), of a call that threw as `Error calling tool…` (byte 250785881,
   * written to the record at 250786040), and of a stop as `{message, task_id, task_type,
   * command}` (byte 255626524). A subagent's result stops no agent: 2.1.310 lets a subagent stop
   * only a task it owns (byte 245704208), and a background subagent's task is its own, so a
   * subagent's `TaskStop` of a subagent it started is refused (`Task <id> is owned by <owner>;
   * agent <caller> cannot stop it.`, byte 255620505).
   */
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

  /**
   * A task notification Claude Code delivered to the session, as its row `uuid`, or to a subagent,
   * as a row of its own or as the attachment of one it took mid-turn (`subagentTaskNotification`).
   * It tells how a child stopped (`ClaudeSubagents`' `notified`), a subagent of a child's own
   * included. It names a job by its call (`<tool-use-id>`) or its task (`<task-id>`), and ends it
   * as its `<status>` says (`notifiedEnd`). A notice with no status is an event of work that runs
   * on, but where it says Claude Code ended a watch itself (`taskNotificationWatchEnd`).
   */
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

  /** Draws again the result of each call whose status the session's work says moved, and lists
   *  the children again where one is a call of a child's own. A result not drawn yet reads its
   *  status as it is drawn. */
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

  /** What a task tool's result did to the list, the session's or a subagent's: nothing where it
   *  failed, and where Claude Code `refused` it or it read the list, a read of the list as it
   *  stood, which goes out again once it is read live. `created` is a create's id where its row
   *  records one; elsewhere the task store's is read. */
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
      // A create of the session's own whose result is still to be read holds one of the store's
      // tasks of its subject, and only that result says which.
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
      this.#setPlan(storedPlan(stored), toolCallId)
    } else if (!this.#tasks.empty) {
      this.#setPlan(plan, toolCallId)
    }
  }

  /** Pins `plan`, the session's list, with the call of its newest update; a done list whose newest
   *  update a turn started after leaves the frame (`agentStreamPlanDone`). */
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

  /** The session's next turn started at `at`, the time of its first prompt's row: a done list the
   *  frame pins leaves it, and each child an earlier turn ended the `subagents` frame. */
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

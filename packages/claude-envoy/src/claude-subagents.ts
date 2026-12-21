// The subagents a Claude Code session starts, as their own records give them: each child's meta
// file and rows beside the session's transcript (`subagents/agent-<agentId>.meta.json` and
// `.jsonl`), the background work of its own its rows start and end, and Claude Code's records of
// its end, each mapped onto the session's work (`AgentWork`), which derives the child's state.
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

/** How many calls, result views, image rows and subagent calls the records keep, the newest. */
export const RECORDS_MAX = 512

/** How often the subagents' directory is read while a child started in this process is to be
 *  found, as often as the transcript follower reads a file that sends no change. */
const SUBAGENTS_POLL_MS = 500

/** A subagent's id as Claude Code names its files with it (`a` and hex digits on 2.1.310). */
const AGENT_ID = /^[\w-]{1,128}$/
const META_FILE = /^agent-([\w-]{1,128})\.meta\.json$/

/** The words a background call's result names its task by in a subagent's own rows, whose results
 *  carry no `toolUseResult` where the call succeeded (2.1.310; a refused call's carries its error's
 *  words): a watch's `Monitor started (task <id>, …`, read only to join a notice or a `TaskStop`
 *  that names the task alone to the call, and a subagent's `agentId: <id>`, which links the
 *  subagent the call started as a child of the session's work (`#link`). */
const WATCH_TASK = /^Monitor started \(task ([\w-]{1,128}),/m
const AGENT_TASK = /^agentId: ([\w-]{1,128})/m

/** The words of a `Bash` result Claude Code 2.1.310 writes where the command runs on in the
 *  background (`pIr` in its binary): started with `run_in_background`, or moved there at a turn's
 *  abort or at the subagent's final response, all in one sentence; and moved at its timeout, by
 *  the person, or to hand the subagent a message. A subagent's successful results carry no
 *  `toolUseResult`, so each opening marks a foreground command as background work, and the rest
 *  names its task. Each counts only at the start of the result's text: a foreground command's own
 *  output can hold the same words on any line. */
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
  /** When the call's row was written, where a child's own call's row is dated. */
  readonly at?: number
}

/** Background work of a child's own that one of its calls started, as `childBackgroundWork` reads
 *  it: its task's id where the result's words name one, and whether it is a `Monitor`'s watch. */
export interface ChildBackgroundWork {
  readonly task: string | undefined
  readonly watch: boolean
}

/** A row of the session's transcript that holds a task notification: its uuid, which is the id of
 *  the event the live view draws of it, the row's time and the notification's words. */
export interface ClaudeNoticeRow {
  readonly uuid: string
  readonly at: number | undefined
  readonly text: string
}

/** A subagent call the session made, until its child is found. */
interface StartRecord {
  readonly title: string | undefined
  readonly agent: string | undefined
  /** Its input asks Claude Code to run the child on in the background (`run_in_background`). */
  readonly background: boolean
  /** When the call's row was written, which dates the child's start. */
  readonly at: number | undefined
  /** Read before the follower caught up: the call is an earlier process's or this one's. */
  readonly restored: boolean
}

/** The start of the subagent a subagent call with `input`, whose row was written at `at`, starts;
 *  `restored` where the call is an earlier process's or was read before the follower caught up. */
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

/** What the records keep of a child the session's work holds, beside the state the work derives. */
export interface ClaudeChild {
  readonly id: string
  title: string | undefined
  agent: string | undefined
  /** A row of the child reached this process while it watched, or its call was read after the
   *  session's transcript was read through: its task tools' results go out at once. */
  live: boolean
  toolCount: number
  /** The calls of the child's already counted, its newest `RECORDS_MAX`. */
  readonly seen: Set<string>
  readonly calls: Map<string, CallRecord>
  activity: string | undefined
  follower: TranscriptFollower | undefined
  /** Whether the child's file is still on its first read, from the moment the child is linked. */
  reading: boolean
  /** The bytes the child's file held when a record of Claude Code's ended the child: those are
   *  its rows, read through, and a row written after them is not read, until a record resumes the
   *  child (`resumed`). Undefined while it runs. */
  closedAt: number | undefined
  /** Where the next line of the child's file to read starts, at or after: every line before it
   *  was read, so a follower made again reads none of them twice. */
  next: number
  /** Where each row of the child's file that holds a picture is, by the row's uuid: as the page
   *  that returned the row read it, or as a read of its picture found it again in the file, so a
   *  picture is read again from its row alone. */
  readonly imageRows: PictureRows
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

/** Whether the message `message` holds results of calls and nothing else. */
function resultsAlone(message: Record<string, unknown> | undefined): boolean {
  const content = message?.["content"]
  return (
    Array.isArray(content) &&
    content.length > 0 &&
    content.every((block) => fieldsOf(block)?.["type"] === "tool_result")
  )
}

/** The background work the child's call `call` started, as its result `content` reads: a
 *  `Monitor`'s watch, which always runs on, a subagent started with `run_in_background`, and a
 *  command started with `run_in_background` or whose result says Claude Code runs it on in the
 *  background (`COMMAND_STARTS`). Undefined for any other call. */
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

/**
 * A subagent's own rows, oldest first, as the session's rows are read from its transcript: each
 * API response one assistant message of its text, thinking and calls, each result of a call, and
 * each prompt the child was handed. Each picture names the child and its row (`s:<agentId>:<uuid>`,
 * `claudeImages`), so its bytes are read from the child's file, and the result of a call that
 * started a subagent of the child's own (`linked`) lists that subagent.
 */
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
  /** Claude Code's own id of the session, which names the directory of its subagents' files. */
  readonly sessionId: string
  /** The session's work: the children's records start, run and end its children on it. */
  readonly work: AgentWork<ClaudeChild>
  readonly publisher: Pick<AgentStreamPublisher, "adapterPage" | "mintCursor">
  readonly warn: (text: string) => void
  readonly pollMs?: number
  /** A child changed, or how many the work forgot did: the list goes out again. */
  readonly changed: () => void
  /** The result of a call of a child's own: the to-do list's fold reads a task tool's, at once
   *  where `live`, the child running in this process once the session's transcript is read
   *  through, and a `TaskStop`'s ends the job it names. */
  readonly callResult: (
    call: CallRecord,
    toolCallId: string,
    failed: boolean,
    at: number | undefined,
    live: boolean,
  ) => void
  /** A call of the child `agentId`'s own started background work that runs on (`work`), at `at`,
   *  which is no subagent the records list. */
  readonly jobStarted: (
    agentId: string,
    toolCallId: string,
    work: ChildBackgroundWork,
    at: number | undefined,
  ) => void
  /** A task notification Claude Code handed a child as a row of its own, or that the child took
   *  mid-turn as an attachment (`subagentTaskNotification`), at `at`. */
  readonly notice: (text: string, at: number | undefined) => void
  /** The session's row `row` holds a task notification read before the child it names was
   *  linked, which names that child now (`childNamed`). */
  readonly named: (row: ClaudeNoticeRow) => void
}

/**
 * The subagents of one Claude Code session, mapped onto the session's work (`work`), which alone
 * derives each child's state. A subagent is found by the meta file Claude Code writes beside the
 * transcript, which names the call that started it (`toolUseId`), or by its call's result
 * (`toolUseResult.agentId`), and starts at the time of its call's row. A subagent a child's own
 * call starts to run on in the background is one too, under that call, found by that call's
 * result's words (`agentId: <id>`); Claude Code keeps its files beside its parent's. Its rows are
 * followed, for its activity and tool count, and each row it writes runs it again. Only Claude
 * Code's own records end it: a child it runs in the background ends with its task notification
 * (`notified`) or with the result of the session's `TaskStop` of it (`stopped`), and one it runs
 * in the foreground with its call's result (`result`), never with its final response. A call that
 * resumes an ended child (`resumed`) runs its next run as that call's work. Past the most a
 * `subagents` frame lists, the work forgets a child, and a later record of it finds it no more;
 * the row of the call that started it keeps it as it showed it then, and its page stays
 * reachable (`ForgottenChildren`).
 */
export class ClaudeSubagents {
  readonly #options: ClaudeSubagentsOptions
  /** Each child the work forgot past its limit, as the row of its call showed it then, and its
   *  file. */
  readonly #forgotten = new ForgottenChildren()
  readonly #starts = new Map<string, StartRecord>()
  /** The child each subagent call of the session's, or of a child's own, started, by the call. */
  readonly #callChildren = new Map<string, string>()
  /** The newest task notification of each task no child was linked to when it was read, by the
   *  task (`notified`), and the session's rows of every notice of the task read till then. */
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
  /** The call each meta file read names, so a meta file of no call of this session's is not read
   *  again at each poll. */
  readonly #metaCalls = new Map<string, string>()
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
    for (const { facts } of this.#options.work.children()) this.#follow(facts)
    this.#watchSubagents()
  }

  /** The follower has read the transcript through. */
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

  /** Lets go of the file of `child`, which the session's work forgot; past its limit
   *  (`pastLimit`), keeps the child as the row of its call shows it now, and its file. */
  forget(id: string, child: ClaudeChild, pastLimit: boolean): void {
    child.follower?.stop()
    child.follower = undefined
    const state = this.#options.work.state(id)?.state
    if (!pastLimit || state === undefined || this.#directory === undefined) return
    this.#forgotten.keep(id, {
      path: join(this.#directory, `agent-${id}.jsonl`),
      started: this.#entry(id, child, state),
    })
  }

  /** A subagent call the session made at `at`, as the call `toolCallId` with `input`. */
  started(toolCallId: string, input: unknown, at: number | undefined): void {
    rememberBoundedEntry(
      this.#starts,
      toolCallId,
      startRecord(input, at, !this.#caughtUp),
      RECORDS_MAX,
    )
    this.#watchSubagents()
  }

  /**
   * The result of the subagent call `toolCallId`, at `at`, with its record `toolUseResult`: it
   * joins the call to the child the record names (`agentId`), and a child Claude Code ran in the
   * foreground returns with it, so it ends the child as completed, or failed where the result is
   * an error. A child Claude Code runs on in the background, as the call's input asked
   * (`run_in_background`) or as the record says it launched it (`status: "async_launched"`,
   * `isAsync`), runs on. The child's id, where the call has one.
   */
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

  /** The child the subagent call `toolCallId` started or resumed, where the records know it. */
  childOf(toolCallId: string): string | undefined {
    return this.#callChildren.get(toolCallId)
  }

  /**
   * The call `toolCallId` resumed the child the agent id `value` names, at `at`, as Claude Code's
   * `SendMessage` resumes a background agent that had finished: where that child is one this
   * session started and has ended, its next run is that call's work (`AgentWork`'s `resumed`), and
   * its file is read again from the first row not read before its end, since the rows of that run
   * follow the end's bound. The call that started the child still lists it, and this call lists
   * none, since it started none.
   */
  resumed(value: unknown, toolCallId: string, at: number | undefined): void {
    const id = stringOf(value)
    if (id === undefined || !this.#options.work.resumed(id, toolCallId, at)) return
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

  /**
   * A task notification says how the background child its `<task-id>` or its `<tool-use-id>`
   * names stopped (`end`), at `at`: Claude Code hands one to the session or, for a subagent of a
   * child's own while that child runs, to the child. Claude Code writes one at each stop of the
   * child, and `completed` also where the child stopped with background work of its own still
   * running and runs again once that work ends, which only the summary's words say (`waits`). So
   * a `completed` one ends the child where the words say it finished, and runs it again where they
   * say it waits; any other ends it. A notice of a task no child is linked to yet is kept, and
   * counts once a child's own rows link it (`#link`): the session's notice of a subagent of a
   * child's own can be read before the child's rows that start it. The session's row of such a
   * notice (`row`) then names the child (`named`), since its event went out naming none.
   */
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

  /** The child a task notification names: its `task`, where that is a child the session's work
   *  knows, else the child of the call `toolCallId`; undefined for a notice of no child. */
  childNamed(toolCallId: string | undefined, task: string | undefined): string | undefined {
    if (task !== undefined && this.#options.work.linked(task)) return task
    return toolCallId === undefined ? undefined : this.#callChildren.get(toolCallId)
  }

  /** The session's `TaskStop` call stopped the agent `task`, at `at`: where that is a child this
   *  session started, it ends `incomplete`, as a stop says nothing of how its work went. Whether
   *  `task` names such a child. */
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

  /** The child `id` as the row of a result that lists it shows it: its title, kind, state and
   *  transcript cursor, for a child the work forgot past its limit as that row showed it then, in
   *  the state the work still gives it; undefined for a child the session's work never held. */
  startedChild(id: string): AgentStreamStartedChild | undefined {
    const { work } = this.#options
    const child = work.facts(id)
    const state = work.state(id)?.state
    if (child === undefined) return this.#forgotten.started(id, state)
    return state === undefined ? undefined : this.#entry(id, child, state)
  }

  /** The child `id` of `child` in `state`, as the row of a result that lists it shows it. */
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

  /** The file of the child `agentId` the session's work keeps or forgot past its limit; undefined
   *  for any other id. */
  #fileOf(agentId: string): string | undefined {
    if (this.#options.work.facts(agentId) === undefined) return this.#forgotten.path(agentId)
    return this.#directory === undefined
      ? undefined
      : join(this.#directory, `agent-${agentId}.jsonl`)
  }

  /** The page of a subagent's own rows a cursor's body after `s:` names: `<agentId>` or
   *  `<agentId>:<end>`, of a child the work keeps or forgot past its limit; once the subagent has
   *  ended, a call of its own with no result has ended with it. Where each row of the page that
   *  holds a picture is in the child's file is kept (`imageRows`) while the work keeps the child,
   *  so each picture the page lists answers its bytes (`imageRow`). */
  async page(sessionID: string, rest: string): Promise<AgentStreamHistoryPage | undefined> {
    const [agentId, endText, ...extra] = rest.split(":")
    const { publisher, work } = this.#options
    const path = agentId === undefined ? undefined : this.#fileOf(agentId)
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

  /** The file of the subagent `agentId` and where in it the row `uuid` that holds a picture is: as
   *  a page of the subagent kept it, else as the file holds it now, which is then kept while the
   *  work keeps the child. Undefined for a child the work neither keeps nor forgot past its limit,
   *  and for a row of its file that holds no picture. */
  async imageRow(
    agentId: string,
    uuid: string,
  ): Promise<{ readonly path: string; readonly line: FileLine } | undefined> {
    const child = this.#options.work.facts(agentId)
    const path = this.#fileOf(agentId)
    if (path === undefined) return undefined
    const kept = child?.imageRows.line(uuid)
    if (kept !== undefined) return { line: kept, path }
    const at = (await this.#childFile(path))?.pictures.get(uuid)
    if (at === undefined) return undefined
    const line = fileLineAt(at.body, at.start)
    child?.imageRows.keep(uuid, line)
    return { line, path }
  }

  /** The rows of the child's file at `path` as it is now, and where each row that holds a picture
   *  is in it, by the row's uuid; undefined where the file cannot be read. */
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

  /** The child `agentId`, which the call `toolCallId` started, as the session's work keeps it: a
   *  new one starts at its call's row (`start`), else at the record that found it (`at`), and the
   *  notice of its task read before it was linked then counts (`notified`), and each of the
   *  session's rows of such a notice names it (`named`). Undefined for one the work forgot. */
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

  /** Ends the child `id` as Claude Code's own record of its end says, at that record's time, and
   *  stops following its file once it is read through. */
  #end(id: string, state: AgentWorkEnd, at: number | undefined): void {
    if (!this.#options.work.ended(id, { state, ...when(at) })) return
    this.#options.changed()
    const child = this.#options.work.facts(id)
    if (child === undefined) return
    child.closedAt = this.#fileSize(child)
    this.#unfollow(child)
  }

  /** Follows the child's file from the first line not read before. The bytes it holds as it is
   *  followed are its rows so far; a row written after them reached this process while it
   *  watched. */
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

  /** The size of the child's file now, or no bound where it cannot be read. */
  #fileSize(child: ClaudeChild): number {
    if (this.#directory === undefined) return Number.POSITIVE_INFINITY
    try {
      return statSync(join(this.#directory, `agent-${child.id}.jsonl`)).size
    } catch {
      return Number.POSITIVE_INFINITY
    }
  }

  /** Stops following an ended child once its file is read through. */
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
    // A row of the child's own, also after its final response, as when it is handed a notice of
    // its own background work: it runs from the row's time, which the session's work weighs
    // against the end of an earlier process. An undated row says nothing of when it ran, and a row
    // of results alone or of a stop (`claudeTurnEnds`) closes a run: a stop writes both after the
    // child stopped.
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

  /** Reads the subagents' directory now, and again each poll while a call this process saw start
   *  a child has not found it. */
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

  /** Links each meta file that names a subagent call of the session's to its child, so a child
   *  Claude Code runs in the foreground is followed before its call's result names it. */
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
        // A child found already is read again only for the kind of agent its call did not name.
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

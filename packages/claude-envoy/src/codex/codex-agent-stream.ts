import type { FileHandle } from "node:fs/promises"
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamControlMessage,
  type AgentStreamHistoryPage,
  type AgentStreamPlan,
  agentStreamFramesSubject,
  agentStreamPlanDone,
  agentStreamSubagentPinned,
} from "@legion/contracts"
import { AgentStreamPublisher, agentStreamKey } from "@legion/pi-shared/agent-stream"
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
import type { ChannelConnection } from "../channel-topics"
import { controlSubscription } from "../control-subscription"
import { lineBytes } from "../file-lines"
import { dated } from "../record-times"
import { fileBody, withOpenedFile } from "../transcript-follower"
import type {
  CodexRollout,
  CodexRowSource,
  RolloutEvent,
  RolloutRead,
  RowPick,
} from "./codex-history"
import { lineImage } from "./codex-pictures"
import {
  CODEX_PROVIDER,
  type CodexCallItemEvent,
  type CodexChildRow,
  type CodexRow,
  type CodexRowContext,
  type CodexToolItemEvent,
  callArguments,
  codexChildPicture,
  codexChildRows,
  codexRow,
} from "./codex-rows"
import { CodexSubagents } from "./codex-subagents"
import {
  type CodexCursor,
  type CodexPlanUpdate,
  type CodexResultFacts,
  codexCallFields,
  codexCommandRecordComes,
  codexCursorBody,
  codexItemFailed,
  codexToolDescriber,
  codexUpdatedPlan,
  isCodexCallItem,
  isHostedItem,
  readCodexCursor,
  readCodexImageLocator,
} from "./codex-tool-kinds"
import { attachmentNote, type CodexTranscriptEvent } from "./codex-transcript"

/**
 * The Agents page's live view of a Codex session.
 *
 * Every conversation row comes from the session's rollout (`./codex-transcript`), including
 * runtime context, hook deliveries, Envoy cards, other agents' words, Codex's own notes for a
 * local picture or sound it could not attach and why a turn failed, each named as the rollout
 * reader named it, a delivered row from the session's inbox. Both a live read and a restart use
 * the rollout's identities and order. The shared publisher turns these rows into the version-1
 * frames the page already draws, only while a viewer watches. The viewer's control subject is
 * answered as the Claude Code and Oh My Pi sessions answer it, "Load earlier turns" included: the
 * shared publisher builds each page from the rollout this stream draws (`attachRollout`,
 * `./codex-history`), and each row of a page is drawn again by the one projection the live view
 * draws it with (`codexRow`, `./codex-rows`).
 *
 * Each call carries its kind, title, status, times and view from the table of kinds
 * (`./codex-tool-kinds`), read from the call's arguments and the record Codex completes for it;
 * a code-mode script's nested call, which Codex records only as such a record, is a call row and
 * a result row of its own at the record's place, keyed by the record's id, and a hosted call's
 * record, which comes first, is read by the hosted call's own rows. The work the session and its
 * subagents start is mapped to the lifecycle events its states are derived from
 * (`./codex-subagents`): each subagent, a subagent's own included, and each command whose output
 * says its process runs on, in a rollout that records every command's end, until that record. A
 * call that started such work reads as the work does, and its result is drawn again each time
 * that status moves; any command's result drawn before its record is drawn again by it. The
 * rollout's records of a turn's end, and the end of the earlier process whose records this
 * process found (`caughtUp`), are the turn boundaries by which the shared publisher gives each
 * call with no result before them `incomplete` (`turnEnded`); a subagent's page does once it has
 * ended. The session's to-do list goes out in the `plan` state frame, from its
 * `update_plan` calls, each of whose results says what it changed in the list before it, and the
 * subagents it and they start in the `subagents` state frame, each with a cursor for a page of
 * its own rows, read from its rollout by the same reader and projection. When the session's next
 * turn starts, a done list leaves the `plan` frame, and each subagent whose end came before that
 * turn leaves the `subagents` frame (`agentStreamSubagentPinned`): Codex writes a subagent's
 * notice to its parent without starting a turn (core/src/agent/control.rs:582-587 at
 * rust-v0.171.0), so an ended subagent stays until a later turn starts. A result that lists
 * subagents shows each as its row does, and goes out again each time one of them changes; a
 * subagent's notice names the subagent it is about. A picture a row holds is listed by its row
 * and part, and its bytes are read again from the row's line when a viewer asks (`imageData`).
 */
export interface CodexAgentStream {
  /** Takes the session's next event, in rollout order, with where the rollout's reader read it
   *  (`read`), which a history page reads the row's words from again. */
  event(event: CodexTranscriptEvent, read?: RolloutRead): void
  /** Takes the next event of the rollout at `path` of the subagent `thread` that the session's
   *  work holds, read from its first line on (`followRollout`, `./codex-history`). */
  childEvent(thread: string, path: string, event: CodexTranscriptEvent): void
  /** Whether the session's work holds the subagent `thread` as ended (`CodexSubagents.ended`). */
  childEnded(thread: string): boolean
  /** Draws the conversation of `rollout`, which its follower hands this stream from its first
   *  line on (`followRollout`, `./codex-history`), and answers "Load earlier turns" with pages of
   *  it. What was drawn before goes. */
  attachRollout(rollout: CodexRollout): void
  /** The rollout's follower has read every line the attached rollout held when it began to follow
   *  it (`followRollout`): those written before the Codex process that writes the session's
   *  records started are an earlier process's, whose turn under way ended with it
   *  (`CodexAgentStreamOptions.codexStarted`). */
  caughtUp(): void
  rebind(sessionId: string): void
  /** The session's NATS connection closed for good and the server opened `connection` in its
   *  place (`channelReopener`): frames go out on it from now on, and the control subject is taken
   *  on it again once the connection is admitted as the session (`admitted`). */
  useConnection(connection: ChannelConnection): void
  stop(): void
}

export interface CodexAgentStreamOptions {
  readonly connection: ChannelConnection
  readonly sessionId: string
  readonly now?: () => number
  readonly warn?: (text: string) => void
  /**
   * Settles once the session's NATS connection is admitted as `session`, where the connection is
   * admitted as one session at a time: under its broker token a `/new`'s new id is the
   * connection's only once the move lands (`followSession`), and a subscribe before then is
   * refused and closed by the server. Where this is absent the connection may take every id's
   * subjects, and the new control subject is taken at once (`AgentStreamOptions.admitted`, the
   * Claude Code live view's).
   */
  readonly admitted?: (session: string) => Promise<void>
  /** Whether a viewer can take this session: false over the listener's relay socket, which
   *  carries no agent stream (`ControlSubscriptionOptions.liveView`). True by default. */
  readonly liveView?: boolean
  /** When the Codex process that writes the session's records started (`processStartedAt`): a
   *  plugin started again, or handed the session, while that process runs follows the turn it
   *  runs. Where it is absent, this stream's own start stands in for it. */
  readonly codexStarted?: number
}

/** The most commands this stream keeps redrawing once Codex completes their records: Codex keeps
 *  that many processes open at once (core/src/unified_exec/mod.rs:77 at rust-v0.171.0). */
const RUNNING_COMMANDS = 64

/** The most results that list subagents this stream draws again as one of their children
 *  changes, the newest: the session's work keeps that many children, each started by one call,
 *  and a result past them still goes out again when its call's status moves (`moved`). */
const LISTED_RESULTS = AGENT_STREAM_TOOL_LIMITS.subagents

/** An event of the rollout, with where the rollout's reader read it. */
interface Taken<T extends CodexTranscriptEvent = CodexTranscriptEvent> {
  readonly event: T
  readonly read: RolloutRead | undefined
}

/** A row as the live view drew it, which a later record of its call draws again in its place
 *  and with what the session knew then. */
interface Drawn<T extends CodexTranscriptEvent> {
  readonly taken: Taken<T>
  readonly place: number
  readonly context: CodexRowContext
}

/** A result that lists subagents, as it was last drawn: its children, and each as its row showed
 *  it (`CodexSubagents.startedChild`), as JSON, or undefined for one the work no longer kept. */
interface Listed {
  readonly children: readonly string[]
  drawn: readonly (string | undefined)[]
}

type ToolCallEvent = Extract<CodexTranscriptEvent, { kind: "tool-call" }>
type ToolResultEvent = Extract<CodexTranscriptEvent, { kind: "tool-result" }>

export function startCodexAgentStream(options: CodexAgentStreamOptions): CodexAgentStream {
  const now = options.now ?? Date.now
  const warn =
    options.warn ?? ((text: string): void => void process.stderr.write(`envoy-channel: ${text}\n`))
  let session = options.sessionId
  const control = controlSubscription({
    connection: options.connection,
    session: () => session,
    ...(options.admitted === undefined ? {} : { admitted: options.admitted }),
    ...(options.liveView === undefined ? {} : { liveView: options.liveView }),
    warn,
    answer: answerControl,
    history: async (request, forSession) => {
      const page = await publisher.answerHistory(forSession, request.before)
      return page === undefined ? undefined : JSON.stringify(page)
    },
  })
  const mint = (body: string): string | undefined => publisher.mintCursor(body)
  /** When the Codex process that writes the session's records started, else this stream: a record
   *  written before it is an earlier process's, whose turn under way, and whose work that ends
   *  with no record of its end, ended with that process. */
  const since = options.codexStarted ?? now()
  /** The calls whose status the session's work moved, or one of whose listed children changed,
   *  while the stream took its latest event, each drawn again once that event is taken
   *  (`redrawMoved`), but one whose result it drew anew, which reads the work as it is. */
  const moved = new Set<string>()
  const subagents = new CodexSubagents(since, {
    callsMoved: (toolCallIds) => {
      for (const toolCallId of toolCallIds) moved.add(toolCallId)
    },
    mint,
    turnStartedAt: () => turnStartedAt,
  })
  const publisher: AgentStreamPublisher = new AgentStreamPublisher({
    answerCursor: (sessionID, body) => answerCursor(sessionID, body),
    // A card that delivers a person's Dispatch message names it on its row (`deliveredRow`).
    dispatchCards: true,
    describeTools: codexToolDescriber(subagents),
    imageData: (_sessionID, locator) => imageData(locator),
    now,
    publish: (subject, payload) => control.publish(subject, payload),
  })
  /** The rollout keeps the record of every call Codex completes (`history`). */
  let paginated = false
  /** The rollout this stream draws, whose index answers "Load earlier turns", once one is
   *  attached. */
  let rollout: CodexRollout | undefined
  /** Preserve rollout order even when two rows share a timestamp or a timestamp moves back. */
  let allocated = 0
  let context: CodexRowContext = { model: undefined, paths: [] }
  const learn = (values: readonly unknown[]): void => {
    let paths: string[] | undefined
    for (const value of values) {
      if (typeof value !== "string" || (paths ?? context.paths).includes(value)) continue
      paths ??= [...context.paths]
      paths.push(value)
    }
    if (paths !== undefined) context = { ...context, paths }
  }
  const toolNames = new Map<string, string>()
  /** The calls drawn that have no result yet: a record Codex completed for one waits for its
   *  result, and one that asked for tasks and failed is drawn again with its record. No result
   *  comes after its turn's end, which lets them go. */
  const calls = new Map<string, Drawn<ToolCallEvent>>()
  /** The record Codex completed for a call of the model's own, held until the call's output. */
  const items = new Map<string, Taken<CodexToolItemEvent>>()
  /** A command's result drawn before Codex completed its record, running or, where its process
   *  exited, final, which that record draws again with its exit code. Its output is the record's. */
  const running = new Map<string, Drawn<ToolResultEvent> & { readonly toolName: string }>()
  /** The session's newest to-do list, from its last `update_plan` call, and where the rollout
   *  holds that call: the next update's result says what it changed against this list. */
  let plan: { readonly plan: AgentStreamPlan; readonly call: RolloutEvent | undefined } | undefined
  /** Each `update_plan` call drawn that has no result yet: the list it wrote and the list before
   *  it, which its result's view compares, and where the rollout holds both calls. */
  const updates = new Map<
    string,
    { readonly update: CodexPlanUpdate; readonly source: CodexRowSource["plan"] }
  >()
  /** When the session's newest turn started: the `subagents` frame holds no child that ended
   *  before it (`agentStreamSubagentPinned`). */
  let turnStartedAt: number | undefined
  /** Each result drawn that lists subagents, by its call, the newest `LISTED_RESULTS`. */
  const listing = new Map<string, Listed>()
  /** A person's message with an item shaped as Codex's note for a local file, and every event
   *  after it, held until the UserMessage that tells the note apart, so that each row keeps its
   *  place in the rollout. */
  let held:
    | {
        readonly message: Taken<Extract<CodexTranscriptEvent, { kind: "attachment-notes" }>>
        readonly later: Taken[]
      }
    | undefined
  /** A turn's rows from its start until it writes anything else, held so that each is hidden with
   *  every path the turn names. Codex writes a turn's context before its `turn_context`
   *  (core/src/session/mod.rs:4340-4355), and a developer message, such as the permissions one
   *  that lists the writable roots, before the environment item that names them
   *  (core/src/context_manager/updates.rs:32-60, core/src/session/world_state.rs:161-241). */
  let opening: Taken[] | undefined
  /** Where the newest row read from a record an earlier process wrote (`since`) stands in the
   *  conversation order (`newestPlace`): that process's end is a turn boundary there
   *  (`caughtUp`). */
  let earlier: number | undefined

  const framesSubject = (): string => agentStreamFramesSubject(session)
  const at = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  /** Each child of `children` as the row of a result that lists it shows it now, as JSON;
   *  undefined for one the session's work no longer keeps. */
  const startedNow = (children: readonly string[]): (string | undefined)[] =>
    children.map((id) => {
      const child = subagents.startedChild(id)
      return child === undefined ? undefined : JSON.stringify(child)
    })
  /** Records `row`, and keeps where the rollout holds it (`source`) in the attached rollout's
   *  index, which a page reads the row's words from again. */
  const draw = (row: CodexRow, source: CodexRowSource | undefined): void => {
    if (!publisher.record(framesSubject(), row.message, false, row.dispatchMessageId)) return
    rollout?.drawn(row, source)
    const toolCallId = row.message["toolCallId"]
    if (row.message.role === "toolResult" && typeof toolCallId === "string") {
      moved.delete(toolCallId)
      const item = (row.message["tool"] as CodexResultFacts | undefined)?.item
      const children = item === undefined ? [] : subagents.children(item)
      if (children.length > 0) {
        const listed = { children, drawn: startedNow(children) }
        rememberBoundedEntry(listing, toolCallId, listed, LISTED_RESULTS)
      }
    }
  }
  /** Where the rollout holds a row read at `read`, drawn with `drawnContext`: the event `pick`
   *  names, the line of the record Codex completed for its call, where it did, and the lines of
   *  the `update_plan` calls whose lists a to-do update's result compares; and the children a
   *  subagent's notice named. */
  const sourceOf = (
    read: RolloutRead | undefined,
    drawnContext: CodexRowContext,
    pick: RowPick,
    facts: {
      readonly toolName?: string | undefined
      readonly item?: Taken<CodexToolItemEvent> | undefined
      readonly plan?: CodexRowSource["plan"]
      readonly subagentIds?: readonly string[] | undefined
    } = {},
  ): CodexRowSource | undefined => {
    if (rollout === undefined || read === undefined) return undefined
    const item = facts.item
    return {
      context: drawnContext,
      pick,
      read,
      ...(facts.toolName !== undefined && { toolName: facts.toolName }),
      ...(item?.read !== undefined && { item: { id: item.event.id, read: item.read } }),
      ...(facts.plan !== undefined && { plan: facts.plan }),
      ...(facts.subagentIds !== undefined && { subagentIds: facts.subagentIds }),
    }
  }
  /** Sends the subagents the `subagents` frame lists now, each but those that ended before the
   *  session's newest turn started, and names to be drawn again each result one of whose
   *  children changed, though its call's status stays (`listing`). `listed` is the work's list,
   *  where the caller read it. */
  const publishSubagents = (listed = subagents.list()): void => {
    const pinned = listed.list.filter((child) => agentStreamSubagentPinned(child, turnStartedAt))
    publisher.setSubagents(framesSubject(), pinned, listed.omitted, listed.runningOmitted)
    for (const [toolCallId, { children, drawn }] of listing) {
      const changed = startedNow(children).some(
        (child, index) => child !== undefined && child !== drawn[index],
      )
      if (changed) moved.add(toolCallId)
    }
  }
  /** Draws again each result whose status the session's work moved, or one of whose listed
   *  children changed (`moved`). */
  const redrawMoved = (): void => {
    for (const toolCallId of moved) {
      publisher.redrawResult(framesSubject(), toolCallId)
      const listed = listing.get(toolCallId)
      if (listed !== undefined) listed.drawn = startedNow(listed.children)
    }
    moved.clear()
  }

  const publishSettings = (): void => {
    if (context.model === undefined) {
      publisher.setSettings(framesSubject(), { reported: false })
      return
    }
    const id = `${CODEX_PROVIDER}/${context.model}`
    publisher.setSettings(framesSubject(), {
      model: id,
      models: [id],
      reported: true,
      thinking: null,
    })
  }

  function answerControl(
    request: AgentStreamControlMessage,
    replying: boolean,
    forSession: string,
  ): string | undefined {
    const answer =
      request.type === "replay" && replying
        ? JSON.stringify(publisher.replay(forSession, request.frames))
        : undefined
    const arming = !publisher.watched
    publisher.noteViewer()
    if (arming) publisher.publishState(agentStreamFramesSubject(forSession))
    return answer
  }

  /** Runs `use` with the rollout of the subagent `thread` the session holds: the file the attached
   *  rollout's follower holds for it (`CodexRollout.withChildFile`), which it reads on where it left
   *  its path, as the session's own rollout is read; a stream handed events with no rollout reads
   *  the file at the path its events named. */
  const withChildFile = async <T>(
    thread: string,
    use: (file: FileHandle) => Promise<T>,
  ): Promise<T | undefined> => {
    const path = subagents.path(thread)
    if (path === undefined) return undefined
    try {
      return await (rollout === undefined
        ? withOpenedFile(path, use)
        : rollout.withChildFile(thread, use))
    } catch {
      return undefined
    }
  }

  /** The rows of the rollout of the subagent `thread` the session holds, as it is now. */
  const childRows = async (thread: string): Promise<CodexChildRow[] | undefined> => {
    const body = await withChildFile(thread, fileBody)
    return body === undefined ? undefined : codexChildRows(body, thread)
  }

  /** The base64 bytes of the picture `locator` names (`codexImageLocator`), read again from the
   *  line of its row alone: in the session's rollout, or in a subagent's, where its page kept that
   *  line (`CodexSubagents.pictureRow`), else where its rollout holds that row now. */
  const imageData = async (locator: string): Promise<string | undefined> => {
    const named = readCodexImageLocator(locator)
    if (named === undefined) return undefined
    let line: string | undefined
    if (named.thread === undefined) {
      const read = rollout?.rowRead(named.key)
      line = read === undefined ? undefined : await rollout?.lineText(read)
    } else {
      const { key, thread } = named
      if (subagents.pictureRow(thread, key) === undefined) {
        const body = await withChildFile(thread, fileBody)
        const picture = body === undefined ? undefined : codexChildPicture(body, key)
        if (picture !== undefined) subagents.keepPictureRow(thread, key, picture)
      }
      const found = subagents.pictureRow(thread, key)
      const bytes =
        found === undefined
          ? undefined
          : await withChildFile(thread, (file) => lineBytes(file, found))
      line = bytes === undefined ? undefined : new TextDecoder().decode(bytes)
    }
    return line === undefined ? undefined : lineImage(line, named.part)?.data
  }

  /** A page of the rows of the subagent `cursor` names, read from its rollout as it is now, each
   *  call with no result `incomplete` once the subagent has ended. Where each row of the page
   *  that holds a picture is in that rollout is kept, so a picture it lists is read from its line. */
  const childPage = async (
    sessionID: string,
    cursor: CodexCursor,
  ): Promise<AgentStreamHistoryPage | undefined> => {
    const rows = await childRows(cursor.thread)
    if (rows === undefined) return undefined
    const handed = cursor.end === undefined ? rows : rows.slice(0, cursor.end)
    const { page, start } = publisher.adapterPage(
      sessionID,
      handed.map((row) => row.message),
      (start) => mint(codexCursorBody({ end: start, thread: cursor.thread })),
      subagents.ended(cursor.thread),
    )
    for (const { message, picture } of handed.slice(start)) {
      const key = agentStreamKey(message)
      if (picture !== undefined && key !== null)
        subagents.keepPictureRow(cursor.thread, key, picture)
    }
    return page
  }

  function answerCursor(
    sessionID: string,
    body: string,
  ): Promise<AgentStreamHistoryPage | undefined> {
    const cursor = readCodexCursor(body)
    return cursor === undefined ? Promise.resolve(undefined) : childPage(sessionID, cursor)
  }
  control.start()
  publishSettings()

  /** Draws a code-mode script's nested call: a call row and a result row from its record. */
  const nested = ({ event, read }: Taken<CodexCallItemEvent>): void => {
    draw(
      codexRow({ item: event, kind: "item-call" }, at(event.at), context),
      sourceOf(read, context, { id: event.id, kind: "item-call" }),
    )
    draw(
      codexRow({ item: event, kind: "item-result" }, at(event.at), context),
      sourceOf(read, context, { id: event.id, kind: "item-result" }),
    )
  }

  /** Takes the record Codex completed for a call: a nested call's rows, or the record of a call
   *  of the model's own, which its result reads, or draws a command's result again with. A hosted
   *  call's record comes before the call's own response item, which reads it in turn. A subagent's
   *  activity is the record of the call it names, where that call has no result yet, and draws
   *  nothing of its own. */
  const recorded = (taken: Taken<CodexToolItemEvent>): void => {
    const { event } = taken
    const { item } = event
    const changed = subagents.item(event, calls.get(event.id)?.taken.event)
    if (isCodexCallItem(item) && !toolNames.has(event.id) && !isHostedItem(item)) {
      nested({ event: { ...event, item }, read: taken.read })
    } else {
      const late = running.get(event.id)
      if (late !== undefined && item.type === "command") {
        running.delete(event.id)
        const facts = { item: taken, toolName: late.toolName }
        draw(
          codexRow(late.taken.event, late.place, late.context, {
            item,
            toolName: late.toolName,
          }),
          sourceOf(late.taken.read, late.context, { id: event.id, kind: "tool-result" }, facts),
        )
      } else if (calls.has(event.id) || isHostedItem(item)) {
        items.set(event.id, taken)
      }
    }
    if (changed) publishSubagents()
  }

  /** Draws a call's result with the record Codex completed for the call, where it did, or with
   *  the lists a to-do update compares, and the call again with that record where it says a call
   *  that asked for tasks failed, so that it asks for none (`codexCallFields`). A command whose
   *  output says its process runs on, in a rollout that keeps every command's record, starts work
   *  its record ends (`CodexSubagents.command`), before its result reads that work's status. A
   *  command's result drawn before its record is kept for that record to draw again
   *  (`codexCommandRecordComes`). */
  const result = ({ event, read }: Taken<ToolResultEvent>): void => {
    const toolName = toolNames.get(event.callId)
    const call = calls.get(event.callId)
    calls.delete(event.callId)
    const item = items.get(event.callId)
    items.delete(event.callId)
    const update = updates.get(event.callId)
    updates.delete(event.callId)
    const place = at(event.at)
    if (item === undefined) subagents.command(event, toolName, paginated)
    draw(
      codexRow(event, place, context, {
        ...(toolName !== undefined && { toolName }),
        ...(item !== undefined && { item: item.event.item }),
        ...(update !== undefined && { plan: update.update }),
      }),
      sourceOf(
        read,
        context,
        { id: event.callId, kind: "tool-result" },
        { item, plan: update?.source, toolName },
      ),
    )
    if (call !== undefined && item !== undefined && codexItemFailed(item.event.item)) {
      const { taken } = call
      const asked = codexCallFields(taken.event.name, callArguments(taken.event.arguments), {
        at: taken.event.at,
        ...(taken.event.namespace !== undefined && { namespace: taken.event.namespace }),
      })
      if (asked.view?.kind === "subagent") {
        draw(
          codexRow(taken.event, call.place, call.context, { item: item.event.item }),
          sourceOf(taken.read, call.context, { id: taken.event.id, kind: "tool-call" }, { item }),
        )
      }
    }
    if (toolName === undefined) return
    if (item === undefined && codexCommandRecordComes({ ...event, toolName }, { paginated })) {
      running.set(event.callId, {
        context,
        place,
        taken: { event: { ...event, output: "" }, read },
        toolName,
      })
      const [oldest] = running.keys()
      if (running.size > RUNNING_COMMANDS && oldest !== undefined) running.delete(oldest)
    }
    if (toolName === "wait_agent" && subagents.waited(event.output, event.at)) publishSubagents()
  }

  const apply = ({ event, read }: Taken): void => {
    switch (event.kind) {
      case "paths":
        learn(event.values)
        return
      case "history":
        paginated = event.paginated
        return
      case "settings":
        if (event.model !== context.model) {
          context = { ...context, model: event.model }
          publishSettings()
        }
        return
      case "turn-started": {
        turnStartedAt = dated(event.at) ?? turnStartedAt
        if (plan !== undefined && agentStreamPlanDone(plan.plan)) {
          publisher.setPlan(framesSubject(), { entries: [] })
        }
        const listed = subagents.list()
        if (listed.list.length > 0) publishSubagents(listed)
        return
      }
      case "turn-ended": {
        calls.clear()
        items.clear()
        updates.clear()
        const through = publisher.newestPlace()
        if (through !== undefined) publisher.turnEnded(framesSubject(), through)
        return
      }
      case "tool-call": {
        toolNames.set(event.callId, event.name)
        const place = at(event.at)
        calls.set(event.callId, { context, place, taken: { event, read } })
        draw(
          codexRow(event, place, context),
          sourceOf(read, context, { id: event.id, kind: "tool-call" }),
        )
        const written = codexUpdatedPlan(event)
        if (written === undefined) return
        const previous = plan
        const call = read === undefined ? undefined : { id: event.id, read }
        plan = { call, plan: written }
        updates.set(event.callId, {
          source:
            call === undefined
              ? undefined
              : { call, ...(previous?.call !== undefined && { previous: previous.call }) },
          update: { plan: written, ...(previous !== undefined && { previous: previous.plan }) },
        })
        publisher.setPlan(framesSubject(), written, event.callId)
        return
      }
      case "tool-item":
        recorded({ event, read })
        return
      case "tool-result":
        result({ event, read })
        return
      case "event":
      case "user":
      case "assistant":
      case "reasoning": {
        // A row outside a turn's opening, such as one of a world-state change Codex writes
        // mid-turn (core/src/session/mod.rs:3416-3448), may be the first to name a path; so may
        // an opening row of a turn that writes no `turn_context`.
        if (event.kind === "event" && event.paths !== undefined) learn(event.paths)
        const named =
          event.kind === "event" && event.agentPath !== undefined
            ? subagents.threadOf(event.agentPath)
            : undefined
        const facts = named === undefined ? {} : { subagentIds: [named] }
        draw(
          codexRow(event, at(event.at), context, facts),
          sourceOf(read, context, { id: event.id, kind: event.kind }, facts),
        )
        return
      }
      default:
        return
    }
  }
  /** Shows the held message's rows in item order, each candidate as Codex's note where the
   *  UserMessage `user` shows it is one and dropped where not or where no UserMessage came, then
   *  applies the events held after it in the order they came. */
  const release = (
    user: Taken<Extract<CodexTranscriptEvent, { kind: "user" }>> | undefined,
  ): void => {
    if (held === undefined) return
    const { message, later } = held
    held = undefined
    for (const item of message.event.items) {
      if (item.kind !== "note") {
        apply({ event: item, read: message.read })
        continue
      }
      if (user === undefined) continue
      const note = attachmentNote(item, user.event)
      if (note === undefined) continue
      draw(
        codexRow({ kind: "note", note }, at(message.event.at), context),
        rollout === undefined || message.read === undefined || user.read === undefined
          ? undefined
          : {
              context,
              pick: { id: item.id, kind: "note" },
              read: message.read,
              user: { id: user.event.id, read: user.read },
            },
      )
    }
    for (const taken of later) apply(taken)
  }

  /** Applies `taken`'s event in its place in the rollout, the rows of a turn's opening once they
   *  are let go among them, holding a person's message that may hold Codex's note for a local
   *  file until its UserMessage (`held`). */
  const take = (taken: Taken): void => {
    const { event } = taken
    if (held !== undefined) {
      switch (event.kind) {
        case "user":
          release({ event, read: taken.read })
          break
        // A message's UserMessage follows it within its turn, before any newer message.
        case "turn-started":
        case "turn-ended":
        case "attachment-notes":
          release(undefined)
          break
        default:
          held.later.push(taken)
          return
      }
    }
    if (event.kind === "attachment-notes") {
      held = { later: [], message: { event, read: taken.read } }
      return
    }
    apply(taken)
  }

  /** Forgets the conversation drawn so far: its places, the paths, tools, calls and subagents it
   *  named, the rows it holds and the rollout it was drawn from; whether it named any subagent. */
  const forget = (): boolean => {
    toolNames.clear()
    calls.clear()
    items.clear()
    running.clear()
    moved.clear()
    updates.clear()
    listing.clear()
    plan = undefined
    turnStartedAt = undefined
    allocated = 0
    earlier = undefined
    paginated = false
    context = { model: context.model, paths: [] }
    held = undefined
    opening = undefined
    rollout = undefined
    return subagents.clear()
  }

  return {
    event(event, read) {
      if (control.stopped) return
      const taken: Taken = { event, read }
      if (opening !== undefined) {
        if (event.kind === "event" || event.kind === "attachment-notes") {
          opening.push(taken)
          return
        }
        const rows = opening
        opening = undefined
        // Each opening row is hidden with every path the turn names: its `turn_context`'s, and
        // those its context items name, for a turn that writes none.
        if (event.kind === "paths") learn(event.values)
        for (const row of rows) {
          if (row.event.kind === "event" && row.event.paths !== undefined) learn(row.event.paths)
        }
        for (const row of rows) take(row)
      }
      take(taken)
      redrawMoved()
      const written = "at" in event ? dated(event.at) : undefined
      if (written !== undefined && written < since) earlier = publisher.newestPlace()
      if (event.kind === "turn-started") opening = []
    },
    caughtUp() {
      if (control.stopped || earlier === undefined) return
      publisher.turnEnded(framesSubject(), earlier)
    },
    childEnded(thread) {
      return subagents.ended(thread)
    },
    childEvent(thread, path, event) {
      if (control.stopped) return
      if (subagents.childEvent(thread, path, event)) publishSubagents()
      redrawMoved()
    },
    attachRollout(next) {
      if (control.stopped) return
      if (forget()) publishSubagents()
      publisher.resetConversation()
      rollout = next
      // Every row of the rollout comes through the ring, from its first line on, so a row is
      // outside the ring only once the ring evicted it, which the publisher keeps track of.
      publisher.attachHistory(session, next)
    },
    rebind(next) {
      if (control.stopped || next === session) return
      session = next
      publisher.reset()
      forget()
      publishSettings()
      // The old id's control subject goes at once, and the new id's is taken once the connection
      // may take it (`CodexAgentStreamOptions.admitted`): a later `/new` before then takes its own.
      control.moved()
    },
    useConnection(next) {
      // A `/new` whose move had not landed when the connection closed is still not admitted, so
      // the subject is taken on the new connection through the gate.
      control.useConnection(next)
    },
    stop() {
      control.stop()
    },
  }
}

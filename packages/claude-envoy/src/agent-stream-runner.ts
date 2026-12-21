// The Agents page's live Claude conversation, turn state and Stop control.
// The channel server supplies the mod link, turn controller and NATS connection.
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_WATCH_INTERVAL_MS,
  type AgentStreamCommand,
  type AgentStreamControlMessage,
  type AgentStreamInterrupt,
  type AgentStreamInterruptAnswer,
  agentStreamFramesSubject,
  parseAgentStreamInterruptAnswer,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { rememberBounded, rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
import type { ModConfigRow, ModEffort, ModEvent } from "../hooks/mod-protocol"
import {
  claudeAgentStreamCommands,
  claudeStepStreamId,
  createClaudeAgentStream,
  isEngineAttachment,
} from "./agent-stream-claude"
import type { ChannelConnection } from "./channel-topics"
import {
  AGENT_STREAM_HELD_ROW_MS,
  AGENT_STREAM_SEEN_ROWS_MAX,
  ClaudePlacement,
  type ProjectedRow,
} from "./claude-placement"
import { ClaudeSessionRecords } from "./claude-session-records"
import { type ClaudeStop, NO_CLAUDE_STOP_PATH } from "./claude-stop"
import { claudeToolDescriber } from "./claude-tool-kinds"
import { type ClaudeTranscript, createClaudeTranscript } from "./claude-transcript"
import {
  type ClaudeTranscriptFollower,
  followClaudeTranscriptEvents,
} from "./claude-transcript-events"
import { controlSubscription } from "./control-subscription"
import type { waitForTranscript } from "./legion-claim"
import type { BridgeTurn, PaneCardInbox } from "./legion-inbox"
import type { ModLink } from "./mod-link"

/** How long the live view waits for the mod to answer one of its reads (`$.session.model()`,
 *  `$.config.list()`, `$.command.list()`). Each is served out of the session's own memory, so a
 *  wait this long means the mod is gone rather than busy, and the header keeps its last values. */
export const AGENT_STREAM_CALL_TIMEOUT_MS = 5_000

export const LIVE_VIEW_READ_FAILED = "the live view could not read this session's "

const INVALID_STOP_ANSWER = "Claude Code did not report a valid Stop outcome"

function stopReason(reason: unknown): string {
  if (typeof reason !== "string") return INVALID_STOP_ANSWER
  const limit = AGENT_STREAM_LIMITS.stopReasonChars
  let bounded = reason
  if (reason.length > limit) {
    let end = 0
    let chars = 0
    for (const char of reason) {
      if (chars === limit) break
      end += char.length
      chars += 1
    }
    bounded = reason.slice(0, end)
  }
  return bounded.trim() === "" ? INVALID_STOP_ANSWER : bounded
}

export interface AgentStreamOptions {
  readonly link: ModLink
  /** The session's own NATS connection: the frames go out on it, and the control subject is
   *  taken on it. The session's NATS user may already publish and subscribe to both. */
  readonly connection: ChannelConnection
  /** The session id the Agents page knows this session by, which both subjects name. */
  readonly sessionId: string
  /** The configuration directory and Claude's own id, which may differ from the Envoy id, and
   *  when the Claude Code process started (`ClaudeSessionRecordsOptions`' `processStarted`). */
  readonly transcript?: {
    readonly configDir: string
    readonly sessionId: string
    readonly processStarted?: number
    readonly discover?: typeof waitForTranscript
  }
  /**
   * Whether the stream follows the session's id through a `/clear`. Claude Code mints a new one on
   * `/clear` and the channel rebinds to it (`adoptHandoff`), so the two are the same id; the
   * stream moves at the mod's report of it, in the order of the conversation's own events, and at
   * the server's adoption of it (`sessionAdopted`), which covers a report the link made before the
   * stream listened. Under the `ENVOY_SESSION_ID` override the session registers a fixed id of
   * its own and the Claude id names nothing Dispatch knows, so the stream stays where it started.
   */
  readonly followsSessionId: boolean
  /**
   * Settles once the session's NATS connection is admitted as `session`, where the connection is
   * admitted as one session at a time: under its broker token a `/clear`'s new id is the
   * connection's only once the move lands (`followSession`), and a subscribe before then is
   * refused and closed by the server. Where this is absent the connection may take every id's
   * subjects, and the new control subject is taken at once.
   */
  readonly admitted?: (session: string) => Promise<void>
  /** Whether a viewer can take this session: false over the listener's relay socket, which
   *  carries no agent stream (`ControlSubscriptionOptions.liveView`). The mod's events still
   *  reach `observe`. True by default. */
  readonly liveView?: boolean
  /** Whether this session is a Legion pane, whose first command the daemon's bridge writes
   *  rather than a person (`./agent-stream-claude`, `PANE_SEEDED_COMMAND`). */
  readonly isPane?: boolean
  /** The pane's records (`./legion-inbox`, `trackPaneCards`): the card or Send a row is, who put
   *  in a pane input row, and the wait for an input's report. */
  readonly paneCards?: Pick<PaneCardInbox, "take" | "senderOf" | "reported">
  /** The bridge or verified tmux controller; without one Stop is unavailable. */
  readonly turnStop?: ClaudeStop
  readonly now?: () => number
  /** How long a row the mod reports waits for the place the transcript follower gives it before
   *  it goes out where it arrived (`AGENT_STREAM_HELD_ROW_MS` when absent). */
  readonly heldRowMs?: number
  /** Where a line of the session's own is written: a failure that must not stop the session, and
   *  the stop line of a press this stream answers without a stop. The server's stderr, through
   *  its tell gate (`./stop-gates`), so a read the link's close at the stop ends says nothing. */
  readonly warn: (text: string) => void
  /**
   * Takes every event this stream reads, before the stream records it. The link's events have one
   * consumer and this is it, so whatever else needs them - the router of a person's messages, and
   * the turn tracking behind it - is handed them here.
   */
  readonly observe?: (event: ModEvent) => void
  /** The Dispatch message a row of the conversation is, which tags that row so the Agents page
   *  shows a person's own message once rather than beside its stored copy. */
  readonly tagFor?: (row: string) => string | undefined
  /** Whether a row of the `command` door is the echo row a `$.command.run` of this session's
   *  claimed (`./mod-session`, `runsCommandRow`), asked by the row's own id. The order below is
   *  what makes it answer for the row being recorded - `observe` hands the session each event
   *  before this stream records it. */
  readonly runsCommandRow?: (row: string) => boolean
  /** Whether a row of the `prompt` door is the row Claude Code wrote for this session's prompt
   *  at the messages a turn never read (`./mod-session`, `runsUnreadPrompt`), asked by the
   *  row's own id: the view draws nothing of it, since that prompt quotes rows it has already
   *  drawn. Answered for the row being recorded by the same order `runsCommandRow` relies on. */
  readonly runsUnreadPrompt?: (row: string) => boolean
  /** Whether this session appended a delivery. The claimed row keeps its ordinary Dispatch
   *  message match. `observe` claims it before the view records the same mod event. */
  readonly appendedRow?: (row: string) => boolean
}

export interface AgentStreamRunner {
  /** Stop the transcript reader and control subject. The input observer ends with the mod link. */
  readonly stop: () => void
  /** Read the session's model and levels again and publish them: a pick has just changed one,
   *  and the header must show it before the reply naming it reaches the page. */
  readonly refresh: () => void
  /** The effort a person's pick put in force, shown by the header at once: Claude Code reports
   *  an effort only on a request of its own, and an idle session makes none. */
  readonly pickedEffort: (effort: ModEffort) => void
  /** The session's NATS connection closed for good and the server opened `connection` in its
   *  place: frames go out on it from now on, and the control subject is taken on it again. */
  readonly useConnection: (connection: ChannelConnection) => void
  /**
   * The server adopted a `/clear`, moving the session from `previous` to `next`
   * (`ChannelSessionOptions.adopted`): a stream still on `previous` moves to `next`. The link tells
   * its listeners of the mod's report of the new id once, and the stream starts only once the
   * session has, so a `/clear` early in the session can be reported before the stream listens; the
   * adoption is what then moves it. A stream the mod's report already moved on is left where it
   * is: the adoption of an earlier `/clear` must not move it back.
   */
  readonly sessionAdopted: (previous: string, next: string) => void
}

/** One restore of the transcript while it runs (`restoreTranscript`). */
interface RestoreAttempt {
  /** Settles once the restore has applied, failed or been given up. */
  readonly done: Promise<void>
  /** The step each row identity noted while this restore applies names, by row uuid: a step named
   *  while the restore that read its row was still applying is superseded once it has. A row noted
   *  before the restore began needs no note: while the follower runs, its step stands at or above
   *  the restore's cut (`ClaudePlacement.restoreCut`); once the follower has stopped, the restore's
   *  read draws the row under its step from the identity the transcript keeps
   *  (`ClaudeTranscript.noteRow`). Either way the restore draws no copy of it. A restore given up
   *  takes its notes with it, so the next one starts with none. */
  readonly notedSteps: Map<string, string>
}

/**
 * Publish this session's conversation for the Agents page's live view (INFRA-1026).
 *
 * The mod's events become messages on the shared publisher (`./agent-stream-claude`), and this
 * answers the viewer's control subject the way Oh My Pi does (`packages/pi-envoy`,
 * `pumpAgentStreamControl`). History never arms a viewer, and a replay from a client that never
 * attached a viewer gets an empty history before arming it. An interrupt uses the turn
 * controller and arms no viewer.
 *
 * What differs from an Oh My Pi session is where the header's values come from. That host reads
 * its model, its levels and its commands out of its own memory; here they are three calls on the
 * mod, over a socket, which a session with no mod never answers. So a refresh is asked for and
 * not waited on: a control message is answered from what the mod said last, and a changed answer
 * reaches the viewer as its own frame a moment later. A session whose mod never connects
 * publishes no settings and no commands, and its conversation stays empty.
 */
export function startAgentStream(options: AgentStreamOptions): AgentStreamRunner {
  const { link, paneCards, turnStop, warn } = options
  const isPane = options.isPane === true
  const now = options.now ?? Date.now
  let session = options.sessionId
  let runtimeSession = options.followsSessionId
    ? session
    : (link.sessionId() ?? options.transcript?.sessionId)
  let transcript: ClaudeTranscriptFollower | undefined
  /** What the followed transcript's own records say: the to-do list, the subagents and images. */
  let records: ClaudeSessionRecords | undefined
  /** One read-through at a time. Hold only projected rows, never the mod's raw events. */
  let journalRead: { readonly rows: ProjectedRow[]; full: boolean } | undefined
  let awaitsSessionEvent =
    !options.followsSessionId &&
    options.transcript !== undefined &&
    runtimeSession !== options.transcript.sessionId
  let lastStepTurn: string | undefined
  let lastStepIndex: number | undefined
  let connection = options.connection
  let nativeTranscript: ClaudeTranscript | undefined
  /** The transcript key the restore drew each response row under that no step identity named then
   *  (`responseKeys`), once the restore has applied. Until it has, the live view has not restored
   *  the transcript. It is the read's map alone, so the read itself is not kept. */
  let restoredKeys: ReadonlyMap<string, string> | undefined
  let restoring: RestoreAttempt | undefined
  // The link can announce /clear before delivering the queued events that preceded it.
  let observedSession = session
  let turn: BridgeTurn | undefined
  let lastTurnId: string | undefined
  let discardedTurnId: string | undefined
  const seenRows = new Set<string>()

  const readTwice = (uuid: string): boolean => {
    if (seenRows.has(uuid)) return true
    rememberBounded(seenRows, uuid, AGENT_STREAM_SEEN_ROWS_MAX)
    return false
  }

  const framesSubject = (): string => agentStreamFramesSubject(session)

  const control = controlSubscription({
    connection,
    session: () => session,
    ...(options.admitted === undefined ? {} : { admitted: options.admitted }),
    ...(options.liveView === undefined ? {} : { liveView: options.liveView }),
    warn,
    answer: answerControl,
    history: async (request, forSession) => {
      const page = await publisher.answerHistory(forSession, request.before)
      return page === undefined ? undefined : JSON.stringify(page)
    },
    interrupt: answerInterrupt,
  })
  const publisher: AgentStreamPublisher = new AgentStreamPublisher({
    answerCursor: async (sessionID, body) => records?.answerCursor(sessionID, body),
    // A card that delivers a person's Dispatch message names it on its row (`appendMessages`).
    dispatchCards: true,
    describeTools: claudeToolDescriber({
      callStartedAt: (toolCallId) => records?.callStartedAt(toolCallId),
      planView: (toolCallId, call) => records?.planView(toolCallId, call),
      result: (toolCallId, own) => records?.result(toolCallId, own) ?? own,
      resultEndedAt: (toolCallId) => records?.resultEndedAt(toolCallId),
      resultView: (toolCallId) => records?.resultView(toolCallId),
      startedChild: (id) => records?.startedChild(id),
    }),
    imageData: async (_sessionID, locator) => records?.imageData(locator),
    now,
    publish: (subject, payload) => control.publish(subject, payload),
  })
  const placement = new ClaudePlacement({
    framesSubject,
    heldRowMs: options.heldRowMs ?? AGENT_STREAM_HELD_ROW_MS,
    noteRow: (identity) => nativeTranscript?.noteRow(identity),
    publisher,
    recordedPlace: (uuid) => nativeTranscript?.placeOf(uuid),
  })
  const stream = createClaudeAgentStream({
    isPane,
    now,
    record: (subject, message, streaming, dispatchId, source) => {
      const row: ProjectedRow = [
        subject,
        message,
        streaming,
        dispatchId,
        transcript === undefined ? undefined : placement.anchor(message, source),
        source.kind === "append" && isEngineAttachment(source),
      ]
      if (journalRead === undefined || journalRead.full) return placement.publish(row)
      journalRead.rows.push(row)
      if (journalRead.rows.length === AGENT_STREAM_LIMITS.historyMessages) {
        // A slow disk must not grow this queue or hold new frames indefinitely.
        journalRead.full = true
        for (const held of journalRead.rows) placement.publish(held)
        journalRead.rows.length = 0
      }
      return undefined
    },
    noteRow: (row) => {
      placement.noteRow(row)
      if (row.stepId === undefined) return
      if (restoredKeys !== undefined) {
        supersedeRestored(row.uuid, row.stepId)
      } else if (restoring !== undefined) {
        rememberBoundedEntry(
          restoring.notedSteps,
          row.uuid,
          row.stepId,
          AGENT_STREAM_SEEN_ROWS_MAX,
          droppedNotedStep,
        )
      }
    },
    noticeChildren: (text) => records?.noticeChildren(text),
    ...(options.appendedRow === undefined ? {} : { appendedRow: options.appendedRow }),
    ...(options.runsCommandRow === undefined ? {} : { runsCommandRow: options.runsCommandRow }),
    ...(options.runsUnreadPrompt === undefined
      ? {}
      : { runsUnreadPrompt: options.runsUnreadPrompt }),
    ...(options.tagFor === undefined ? {} : { tagFor: options.tagFor }),
    ...(paneCards === undefined ? {} : { paneSender: (row: string) => paneCards.senderOf(row) }),
  })

  /** A restore draws a response under its transcript key when no step identity named its row yet:
   *  a step's first snapshot can reach this process after the restore read the row. Once the row's
   *  identity names its step and the restore has drawn the copy, the step's frame supersedes that
   *  copy (`supersede`). */
  function supersedeRestored(uuid: string, stepId: string): void {
    const copy = restoredKeys?.get(uuid)
    if (copy === undefined) return
    publisher.supersede(framesSubject(), `m:${claudeStepStreamId(stepId)}`, `m:${copy}`)
  }

  /** The bound drops the oldest step noted while a restore applies (`RestoreAttempt.notedSteps`).
   *  The restore may have drawn that row under its transcript key, and then the copy stays beside
   *  the step. */
  function droppedNotedStep(uuid: string, stepId: string): void {
    warn(
      `the live view noted more than ${AGENT_STREAM_SEEN_ROWS_MAX} rows while the restore of the transcript applies and dropped its note that row ${uuid} is step ${stepId}: if the restore drew that row under its transcript key, that copy stays beside the step`,
    )
  }

  function attachTranscript(changed = false): void {
    restoredKeys = undefined
    restoring = undefined
    nativeTranscript = undefined
    if (
      options.transcript === undefined ||
      runtimeSession === undefined ||
      options.liveView === false
    ) {
      return
    }
    if (!options.followsSessionId) {
      publisher.setConversation(agentStreamFramesSubject(session), runtimeSession, changed)
    }
    nativeTranscript = createClaudeTranscript({
      appendMessages: stream.appendMessages,
      canShowNativeAppend: stream.canShowNativeAppend,
      configDir: options.transcript.configDir,
      sessionId: runtimeSession,
      children: (text) => records?.noticeChildren(text),
      ...(options.tagFor === undefined ? {} : { tagFor: options.tagFor }),
      warn,
    })
    publisher.attachHistory(session, nativeTranscript, () => restoredKeys === undefined)
  }
  attachTranscript()

  function restoreTranscript(): Promise<void> | undefined {
    const reader = nativeTranscript
    if (reader === undefined || restoredKeys !== undefined) return undefined
    if (restoring !== undefined) return restoring.done
    const notedSteps = new Map<string, string>()
    const current = (): boolean => !control.stopped && restoring?.done === done
    const done: Promise<void> = reader
      .read()
      .then(async (read) => {
        if (read === undefined || !current()) return
        // A restore of a row the live view has not drawn yet would draw a response under its
        // transcript identity beside the live one.
        const priorTo = placement.restoreCut(read)
        const applied = await publisher.restoreHistory(read, priorTo, current)
        if (applied && current()) {
          restoredKeys = read.responseKeys()
          for (const [uuid, stepId] of notedSteps) supersedeRestored(uuid, stepId)
        }
      })
      .catch((error: unknown) => {
        if (current()) warn(`${LIVE_VIEW_READ_FAILED}transcript — ${messageFor(error)}`)
      })
      .finally(() => {
        if (restoring?.done === done) restoring = undefined
      })
    restoring = { done, notedSteps }
    return done
  }
  /** What the mod last said of the session's model, its `/config` rows and its commands. They
   *  survive a session id change: the process and its model do not change with the id. */
  let model: string | undefined
  let configRows: readonly ModConfigRow[] | undefined
  let listedCommands: readonly AgentStreamCommand[] | undefined
  let readingSettings = false
  let readingCommands = false
  /** Whether a viewer has ever armed this session, and when a watch last refreshed the commands:
   *  both as the Oh My Pi pump keeps them. */
  let viewerAttached = false
  let commandsRefreshedOnWatchAt = Number.NEGATIVE_INFINITY
  let reannounce = false
  /** Whether the mod has said anything at all, which is when its reads are first worth making. */
  let primed = false

  /** Stops the follower. No follower places a row after it, so the rows that wait for one, for a
   *  place or for a read through the journal head, go out first, each where it arrived, under the
   *  session they were reported in; once the stream has stopped none goes out, and a later
   *  process's replay draws each row Claude Code wrote at its place. */
  const stopTranscript = (): void => {
    const owner = transcript
    const read = journalRead
    transcript = undefined
    journalRead = undefined
    records?.stop()
    records = undefined
    try {
      if (!control.stopped) {
        for (const row of read?.rows ?? []) placement.publish(row)
        placement.releaseHeld()
      }
    } finally {
      placement.reset()
      owner?.stop()
    }
  }

  const follow = (): void => {
    const reader = nativeTranscript
    if (options.transcript === undefined || runtimeSession === undefined || reader === undefined) {
      return
    }
    const current = (): boolean => !control.stopped && transcript === owner
    const { processStarted } = options.transcript
    /** The place of the newest row the process that ran the session before this one wrote, read
     *  since that process's end was last reported: the turn it ran ended with it. */
    let earlierThrough: number | undefined
    const turnEnded = (through: number | undefined): void => {
      if (through !== undefined) publisher.turnEnded(framesSubject(), through)
    }
    const earlierEnded = (): void => {
      turnEnded(earlierThrough)
      earlierThrough = undefined
    }
    const owned = new ClaudeSessionRecords({
      configDir: options.transcript.configDir,
      framesSubject,
      publisher,
      readThrough: () => (current() ? owner?.flush() : undefined),
      ...(options.transcript.processStarted === undefined
        ? {}
        : { processStarted: options.transcript.processStarted }),
      sessionId: runtimeSession,
      warn,
    })
    const owner = followClaudeTranscriptEvents({
      backfill: (rows, through) => {
        if (!current()) return
        placement.backfill(rows, through)
        earlierEnded()
        owned.caughtUp()
      },
      children: (text) => owned.noticeChildren(text),
      configDir: options.transcript.configDir,
      ...(options.transcript.discover === undefined
        ? {}
        : { discover: options.transcript.discover }),
      failed: () => {
        if (current()) stopTranscript()
      },
      found: (path) => {
        if (current()) owned.transcript(path)
      },
      observe: (row, at) => {
        if (current()) owned.row(row, at)
      },
      place: (uuid, time, takesPlace, ownEvent) => {
        if (!current()) return undefined
        const dated = processStarted !== undefined && time !== undefined
        if (dated && time >= processStarted) earlierEnded()
        const position = placement.place(uuid, time, takesPlace, ownEvent)
        if (dated && time < processStarted) earlierThrough = placement.placedThrough
        return position
      },
      ready: reader.readIdentities(),
      record: (row) => {
        if (current()) placement.record(row)
      },
      sessionId: runtimeSession,
      turnEnded: () => {
        if (current()) turnEnded(placement.placedThrough)
      },
      warn,
    })
    transcript = owner
    if (owner === undefined) owned.stop()
    else records = owned
  }

  const readThrough = (): void => {
    if (journalRead !== undefined) return
    const pending = transcript?.flush()
    if (pending === undefined) return
    const read = { rows: [] as ProjectedRow[], full: false }
    journalRead = read
    void pending
      .then(() => {
        if (journalRead !== read || control.stopped) return
        journalRead = undefined
        for (const row of read.rows) placement.publish(row)
      })
      .catch((error: unknown) => {
        if (journalRead === read) journalRead = undefined
        if (!control.stopped) {
          warn(`the live view could not read the journal head — ${messageFor(error)}`)
        }
      })
  }

  function unavailableReason(): string | undefined {
    const capability = turnStop?.capability
    if (!isPane && !link.connected()) {
      turn = undefined
      if (capability?.stoppable === true) return "this session has no reachable Claude Code mod"
    }
    if (capability === undefined) return NO_CLAUDE_STOP_PATH
    if (!capability.stoppable) return stopReason(capability.reason)
    if (turn !== undefined) return undefined
    return isPane
      ? "this session has no current turn state from the Legion bridge"
      : "this session has no current turn state from the Claude Code mod"
  }

  function publishTurn(): void {
    if (control.stopped || options.liveView === false) return
    const reason = unavailableReason()
    const running =
      turn?.running === true
        ? { running: true as const, turnId: turn.turn }
        : { running: false as const }
    publisher.setTurn(
      framesSubject(),
      reason === undefined
        ? { ...running, stoppable: true }
        : { ...running, stoppable: false, reason },
    )
  }

  function reportTurn(next: BridgeTurn | undefined): void {
    if (!isPane && options.followsSessionId && observedSession !== session) return
    if (next?.running === true) {
      if (next.turn === discardedTurnId) return
      lastTurnId = next.turn
    }
    turn = next
    publishTurn()
  }

  function resetTurn(): void {
    discardedTurnId = lastTurnId
    if (turn?.running === true) turn = { running: false }
    publishTurn()
  }

  function observeTurnEvent(event: ModEvent): void {
    switch (event.kind) {
      case "hello":
        observedSession = event.sessionId
        break
      case "session-id":
        observedSession = event.sessionId
        if (!options.followsSessionId) resetTurn()
        break
      case "session-end":
        if (!options.followsSessionId || observedSession === session) resetTurn()
        break
      case "turn-start":
        if (options.followsSessionId && observedSession !== session) {
          // A pane verification can repeat this event's id later.
          discardedTurnId = event.turnId
        } else if (turnStop?.watchTurns === undefined) {
          reportTurn({ running: true, turn: event.turnId })
        }
        break
      case "turn-complete":
        if (turnStop?.watchTurns === undefined && turn?.running && turn.turn === event.turnId) {
          reportTurn({ running: false })
        }
        break
    }
  }

  async function answerInterrupt(
    request: AgentStreamInterrupt,
  ): Promise<AgentStreamInterruptAnswer> {
    const v = AGENT_STREAM_PROTOCOL
    const began = performance.now()
    // A press answered here reaches no stop path, so its stop line is written here, in the
    // shape `./claude-stop` writes the others in.
    const logPress = (outcome: "cannot_stop" | "nothing"): void => {
      const capability = turnStop?.capability
      const path = capability?.stoppable === true ? capability.path : "none"
      const ms = Math.round(performance.now() - began)
      warn(
        `stop ${JSON.stringify({ session, path, turn: request.turnId, outcome, withdrawn: [], ms })}`,
      )
    }
    const reason = unavailableReason()
    if (reason !== undefined) {
      logPress("cannot_stop")
      return { v, outcome: "cannot_stop", reason }
    }
    if (turnStop === undefined || turn?.running !== true || turn.turn !== request.turnId) {
      logPress("nothing")
      return { v, outcome: "nothing_to_stop" }
    }
    try {
      const result = await turnStop.stopTurn(request.turnId)
      switch (result.outcome) {
        case "nothing":
          return { v, outcome: "nothing_to_stop" }
        case "cannot_stop":
          return { v, outcome: "cannot_stop", reason: stopReason(result.reason) }
        case "stopped": {
          const answer = parseAgentStreamInterruptAnswer({
            v,
            outcome: "stopped",
            withdrawn: result.withdrawn,
          })
          if (answer !== null) return answer
          break
        }
      }
    } catch (error) {
      return { v, outcome: "cannot_stop", reason: stopReason(messageFor(error)) }
    }
    return { v, outcome: "cannot_stop", reason: INVALID_STOP_ANSWER }
  }

  const publishSettings = (): void => {
    publisher.setSettings(framesSubject(), stream.settings(model, configRows))
  }

  const publishCommands = (): void => {
    if (listedCommands !== undefined) publisher.setCommands(framesSubject(), listedCommands)
  }

  /** Read the session's model and its `/config` rows, and publish what they say. One read at a
   *  time: a watch arrives every ten seconds and the answers rarely change. */
  const refreshSettings = (): void => {
    if (control.stopped || readingSettings || !link.connected()) return
    readingSettings = true
    void Promise.all([
      link.request("session.model", undefined, { timeoutMs: AGENT_STREAM_CALL_TIMEOUT_MS }),
      link.request("config.list", undefined, { timeoutMs: AGENT_STREAM_CALL_TIMEOUT_MS }),
    ])
      .then(([answeredModel, rows]) => {
        model = answeredModel
        configRows = rows
        if (!control.stopped) publishSettings()
      })
      .catch((error: unknown) => {
        warn(`${LIVE_VIEW_READ_FAILED}model — ${messageFor(error)}`)
      })
      .finally(() => {
        readingSettings = false
      })
  }

  const refreshCommands = (): void => {
    if (control.stopped || readingCommands || !link.connected()) return
    readingCommands = true
    void link
      .request("command.list", undefined, { timeoutMs: AGENT_STREAM_CALL_TIMEOUT_MS })
      .then((commands) => {
        listedCommands = claudeAgentStreamCommands(commands)
        if (!control.stopped) publishCommands()
      })
      .catch((error: unknown) => {
        warn(`${LIVE_VIEW_READ_FAILED}commands — ${messageFor(error)}`)
      })
      .finally(() => {
        readingCommands = false
      })
  }

  /** Answers one `replay` or `watch` message on the control subject of `forSession`
   *  (`ControlSubscriptionOptions.answer`), the way every Oh My Pi session does
   *  (`packages/pi-envoy`, `pumpAgentStreamControl`). A declaration: the control subscription is
   *  made before it. */
  function answerControl(
    request: AgentStreamControlMessage,
    replying: boolean,
    forSession: string,
  ): string | undefined | Promise<string | undefined> {
    // The mod link has no disconnect event; the viewer's watch also checks liveness.
    publishTurn()
    refreshSettings()
    if (
      request.type === "replay" ||
      !viewerAttached ||
      now() - commandsRefreshedOnWatchAt >= AGENT_STREAM_WATCH_INTERVAL_MS
    ) {
      refreshCommands()
      if (request.type === "watch" && viewerAttached) commandsRefreshedOnWatchAt = now()
    }
    // Taken before this message arms anything, so a bare replay from a client that never
    // attached a viewer gets an empty history rather than the ring.
    const wantsReplay = request.type === "replay" && replying
    const arming = !publisher.watched
    const bare =
      wantsReplay && arming
        ? JSON.stringify(publisher.replay(forSession, request.frames))
        : undefined
    publisher.noteViewer()
    viewerAttached = true
    const reader = nativeTranscript
    const attempt = restoreTranscript()
    if (arming || reannounce) publisher.publishState(agentStreamFramesSubject(forSession))
    if (reannounce) {
      reannounce = false
      publisher.publishReplacement(agentStreamFramesSubject(forSession))
    }
    if (!wantsReplay || arming) return bare
    if (attempt === undefined) return JSON.stringify(publisher.replay(forSession, request.frames))
    return attempt.then(() => {
      if (nativeTranscript !== reader) return undefined
      return JSON.stringify(publisher.replay(forSession, request.frames))
    })
  }

  /** A `/clear` ends the conversation and the process goes on under `next`: the ring holds the
   *  previous one, and a viewer opening the new id must not be served it. */
  const moveTo = (next: string): void => {
    if (control.stopped || next === runtimeSession) return
    const sameSubject = !options.followsSessionId
    stopTranscript()
    runtimeSession = next
    if (options.followsSessionId) session = next
    seenRows.clear()
    lastStepTurn = undefined
    lastStepIndex = undefined
    stream.reset()
    if (sameSubject) {
      publisher.resetConversation()
      publisher.replaceConversation(framesSubject())
      // The next watch also covers a viewer that did not receive the clearing frame.
      reannounce = true
      publishSettings()
    } else {
      publisher.reset()
      resetTurn()
      viewerAttached = false
      reannounce = false
      commandsRefreshedOnWatchAt = Number.NEGATIVE_INFINITY
      // Settings and commands still hold after the conversation resets.
      publishSettings()
      publishCommands()
    }
    if (options.followsSessionId) control.moved()
    attachTranscript(sameSubject)
    follow()
  }
  // The link announces the id before the matching event reaches the iterator. Fence the old
  // file immediately. Earlier mod events in that batch still reach the input router, but do not
  // enter the new conversation.
  link.onSessionId((next) => {
    if (control.stopped || next === runtimeSession) return
    awaitsSessionEvent = true
    moveTo(next)
  })
  follow()
  if (!isPane && options.liveView !== false) {
    link.onConnected(() => {
      turn = undefined
      publishTurn()
    })
  }
  const unwatchTurn = options.liveView === false ? undefined : turnStop?.watchTurns?.(reportTurn)
  publishTurn()

  const reading = (async (): Promise<void> => {
    for await (const event of link.events) {
      if (!primed) {
        primed = true
        refreshSettings()
        refreshCommands()
      }
      if (event.kind === "append" && readTwice(event.uuid)) continue
      if (event.kind === "model") model = event.model
      // Every event, before the gates below: the turn state follows the mod's own order,
      // including the events a `/clear` keeps out of the new conversation.
      if (!isPane && options.liveView !== false) observeTurnEvent(event)
      // A pane input whose report has not come waits for it, within a bound of its own
      // (`INPUT_REPORT_WAIT_MS`): the bridge queues the report just before the input, on a writer
      // of its own, so the report can land just after the row. The events behind it wait too, so
      // they keep their order.
      const reporting =
        control.stopped || awaitsSessionEvent ? undefined : paneCards?.reported(event)
      if (reporting !== undefined) await reporting
      const paneCard = control.stopped || awaitsSessionEvent ? undefined : paneCards?.take(event)
      // A pane card or Send whose record names a person's Dispatch message names it on its row's
      // event, as the mod's stamp names a terminal one's (`ModEvent`'s `dispatchMessageId`): the
      // router records the row as that message before the stream draws it.
      const named: ModEvent =
        paneCard?.dispatchMessageId !== undefined && event.kind === "append"
          ? { ...event, dispatchMessageId: paneCard.dispatchMessageId }
          : event
      options.observe?.(named)
      if (control.stopped) continue
      if (awaitsSessionEvent) {
        if (
          (event.kind === "hello" || event.kind === "session-id") &&
          event.sessionId === runtimeSession
        ) {
          awaitsSessionEvent = false
        }
        continue
      }
      const firstStep =
        event.kind === "step" && (event.turnId !== lastStepTurn || event.index !== lastStepIndex)
      if (firstStep) {
        lastStepTurn = event.turnId
        lastStepIndex = event.index
        placement.endStep()
      }
      if (event.kind === "turn-start" || event.kind === "turn-complete") placement.endStep()
      if (event.kind === "append") {
        placement.reported(event.uuid)
        if (event.door === "response") placement.anchorResponse(event.uuid)
      }
      const runtimeDelivery =
        paneCard !== undefined ||
        (event.kind === "append" &&
          event.door === "delivery" &&
          event.origin.kind !== "composer" &&
          event.origin.kind !== "peer")
      // Read through an already-followed file before a response or delivery is drawn. Only the
      // projected frames wait; the next event still reaches the input router immediately.
      if ((firstStep && event.at !== undefined && Number.isFinite(event.at)) || runtimeDelivery) {
        readThrough()
      }
      if (event.kind === "append" && placement.transcriptHolds(event.uuid)) continue
      stream.record(framesSubject(), named, paneCard?.text)
      // A step is the one event that can change the thinking level, and the model event is the
      // mod's own report of a model change: neither is worth a read of the mod to notice.
      if (event.kind === "step" || event.kind === "model") publishSettings()
    }
  })()
  void reading
    .finally(() => {
      try {
        // The session's events end with its process: a subagent still running ends with it, then.
        records?.ended(now())
        stopTranscript()
      } finally {
        if (!isPane) {
          turn = undefined
          publishTurn()
        }
      }
    })
    .catch((error: unknown) => {
      if (!control.stopped) {
        warn(`the live view stopped reading this session's events — ${messageFor(error)}`)
      }
    })

  control.start()

  return {
    refresh(): void {
      refreshSettings()
    },
    pickedEffort(effort: ModEffort): void {
      if (control.stopped) return
      stream.pickedEffort(effort)
      publishSettings()
    },
    stop(): void {
      control.stop()
      stopTranscript()
      unwatchTurn?.()
    },
    useConnection(next: ChannelConnection): void {
      // A NATS reconnection changes where a frame goes, not which Claude transcript owns it.
      reannounce = true
      if (connection !== next) {
        connection = next
        restoring = undefined
      }
      control.useConnection(next)
      publisher.publishState(framesSubject())
    },
    sessionAdopted(previous: string, next: string): void {
      if (options.followsSessionId && session === previous) {
        awaitsSessionEvent = false
        moveTo(next)
      }
    },
  }
}

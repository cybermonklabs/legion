import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_WATCH_INTERVAL_MS,
  type AgentStreamCommand,
  type AgentStreamControlMessage,
  type AgentStreamInterrupt,
  type AgentStreamInterruptAnswer,
  type AgentStreamToolApproval,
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
  type BridgeApprovals,
  bridgeApprovals,
  type ClaudeToolApprovals,
  claudeApprovalJournal,
} from "./claude-bridge-approvals"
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
  readonly connection: ChannelConnection
  readonly sessionId: string
  readonly transcript?: {
    readonly configDir: string
    readonly sessionId: string
    readonly processStarted?: number
    readonly discover?: typeof waitForTranscript
  }
  readonly followsSessionId: boolean
  readonly admitted?: (session: string) => Promise<void>
  readonly liveView?: boolean
  readonly isPane?: boolean
  readonly paneCards?: Pick<PaneCardInbox, "take" | "senderOf" | "reported">
  readonly turnStop?: ClaudeStop
  readonly bridgeApprovalSocket?: string
  readonly toolApprovals?: ClaudeToolApprovals
  readonly now?: () => number
  readonly heldRowMs?: number
  readonly warn: (text: string) => void
  readonly observe?: (event: ModEvent) => void
  readonly tagFor?: (row: string) => string | undefined
  readonly runsCommandRow?: (row: string) => boolean
  readonly runsUnreadPrompt?: (row: string) => boolean
  readonly appendedRow?: (row: string) => boolean
}

export interface AgentStreamRunner {
  readonly stop: () => void
  readonly disconnected: () => void
  readonly refresh: () => void
  readonly pickedEffort: (effort: ModEffort) => void
  readonly useConnection: (connection: ChannelConnection) => void
  readonly sessionAdopted: (previous: string, next: string) => void
}

interface RestoreAttempt {
  readonly done: Promise<void>
  readonly notedSteps: Map<string, string>
}

export function startAgentStream(options: AgentStreamOptions): AgentStreamRunner {
  const { link, paneCards, turnStop, warn } = options
  const isPane = options.isPane === true
  const now = options.now ?? Date.now
  let session = options.sessionId
  let runtimeSession = options.followsSessionId
    ? session
    : (link.sessionId() ?? options.transcript?.sessionId)
  let transcript: ClaudeTranscriptFollower | undefined
  let records: ClaudeSessionRecords | undefined
  let journalRead: { readonly rows: ProjectedRow[]; full: boolean } | undefined
  let awaitsSessionEvent =
    !options.followsSessionId &&
    options.transcript !== undefined &&
    runtimeSession !== options.transcript.sessionId
  let lastStepTurn: string | undefined
  let lastStepIndex: number | undefined
  let connection = options.connection
  let nativeTranscript: ClaudeTranscript | undefined
  let restoredKeys: ReadonlyMap<string, string> | undefined
  let restoring: RestoreAttempt | undefined
  let observedSession = session
  let turn: BridgeTurn | undefined
  let lastTurnId: string | undefined
  let discardedTurnId: string | undefined
  let bridge: BridgeApprovals | undefined
  let approvals: ClaudeToolApprovals | undefined
  let unwatchApprovals: (() => void) | undefined
  let approvalHistory: Promise<void> | undefined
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
      if (request.before !== AGENT_STREAM_HISTORY_PROBE && approvalHistory !== undefined) {
        await approvalHistory
      }
      const page = await publisher.answerHistory(forSession, request.before)
      return page === undefined ? undefined : JSON.stringify(page)
    },
    interrupt: answerInterrupt,
    approval: async (decision) => {
      if (control.stopped || connection.isClosed() || !publisher.approvalSurfaceReady) {
        return "unavailable"
      }
      return approvals === undefined ? "unavailable" : approvals.decide(decision)
    },
  })
  const publisher: AgentStreamPublisher = new AgentStreamPublisher({
    answerCursor: async (sessionID, body) => records?.answerCursor(sessionID, body),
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

  function supersedeRestored(uuid: string, stepId: string): void {
    const copy = restoredKeys?.get(uuid)
    if (copy === undefined) return
    publisher.supersede(framesSubject(), `m:${claudeStepStreamId(stepId)}`, `m:${copy}`)
  }

  function droppedNotedStep(uuid: string, stepId: string): void {
    warn(
      `the live view noted more than ${AGENT_STREAM_SEEN_ROWS_MAX} rows while the restore of the transcript applies and dropped its note that row ${uuid} is step ${stepId}: if the restore drew that row under its transcript key, that copy stays beside the step`,
    )
  }

  function watchApprovalConnection(on: ChannelConnection): void {
    if (bridge === undefined) return
    const closed = (): void => {
      if (connection === on) bridge?.surface(false)
    }
    void on.closed().then(closed, closed)
  }

  function attachApprovals(): void {
    unwatchApprovals?.()
    unwatchApprovals = undefined
    approvals = undefined
    bridge = undefined
    approvalHistory = undefined
    if (options.liveView === false || runtimeSession === undefined) return
    const nativeSession = runtimeSession
    const report = (approval: AgentStreamToolApproval): void => {
      if (!control.stopped && nativeSession === runtimeSession) publisher.setToolApproval(approval)
    }
    const journal =
      options.transcript === undefined
        ? undefined
        : claudeApprovalJournal(options.transcript.configDir, nativeSession, report, warn)
    approvalHistory = journal?.ready
    if (options.bridgeApprovalSocket !== undefined) {
      bridge = bridgeApprovals(options.bridgeApprovalSocket, nativeSession, warn)
      watchApprovalConnection(connection)
    }
    approvals = bridge ?? options.toolApprovals
    const savedByBridge = bridge !== undefined
    unwatchApprovals = approvals?.watch((approval) => {
      if (journal === undefined) report(approval)
      else journal.receive(approval, savedByBridge)
    })
  }

  function attachTranscript(changed = false): void {
    attachApprovals()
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
        if (approvalHistory !== undefined) await approvalHistory
        if (read === undefined || !current()) return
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
  let model: string | undefined
  let configRows: readonly ModConfigRow[] | undefined
  let listedCommands: readonly AgentStreamCommand[] | undefined
  let readingSettings = false
  let readingCommands = false
  let viewerAttached = false
  let commandsRefreshedOnWatchAt = Number.NEGATIVE_INFINITY
  let reannounce = false
  let primed = false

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

  function answerControl(
    request: AgentStreamControlMessage,
    replying: boolean,
    forSession: string,
  ): string | undefined | Promise<string | undefined> {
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
    const wantsReplay = request.type === "replay" && replying
    const arming = !publisher.watched
    const bare =
      wantsReplay && arming
        ? JSON.stringify(publisher.replay(forSession, request.frames))
        : undefined
    publisher.noteViewer(request.approvals === true)
    if (request.approvals === true) bridge?.surface(publisher.approvalSurfaceReady)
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
      reannounce = true
      publishSettings()
    } else {
      publisher.reset()
      resetTurn()
      viewerAttached = false
      reannounce = false
      commandsRefreshedOnWatchAt = Number.NEGATIVE_INFINITY
      publishSettings()
      publishCommands()
    }
    if (options.followsSessionId) control.moved()
    attachTranscript(sameSubject)
    follow()
  }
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
      if (!isPane && options.liveView !== false) observeTurnEvent(event)
      const reporting =
        control.stopped || awaitsSessionEvent ? undefined : paneCards?.reported(event)
      if (reporting !== undefined) await reporting
      const paneCard = control.stopped || awaitsSessionEvent ? undefined : paneCards?.take(event)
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
      if ((firstStep && event.at !== undefined && Number.isFinite(event.at)) || runtimeDelivery) {
        readThrough()
      }
      if (event.kind === "append" && placement.transcriptHolds(event.uuid)) continue
      stream.record(framesSubject(), named, paneCard?.text)
      if (event.kind === "step" || event.kind === "model") publishSettings()
    }
  })()
  void reading
    .finally(() => {
      try {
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
    disconnected(): void {
      bridge?.surface(false)
    },
    stop(): void {
      control.stop()
      unwatchApprovals?.()
      stopTranscript()
      unwatchTurn?.()
    },
    useConnection(next: ChannelConnection): void {
      reannounce = true
      if (connection !== next) {
        bridge?.surface(false)
        connection = next
        watchApprovalConnection(next)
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

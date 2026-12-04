// The Agents page's live view of one Claude Code session (INFRA-1026): the mod's events as the
// conversation, the two header frames read off the mod's own `$` calls, and the control subject a
// viewer takes this session on. It is driven by the channel server (`./envoy-channel-server`),
// which gives it the link and the session's NATS connection, and it reaches nothing of that
// server's: a subject is a string, and every collaborator arrives as an option.
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_WATCH_INTERVAL_MS,
  type AgentStreamCommand,
  type AgentStreamControlMessage,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AgentStreamPosition,
  AgentStreamPublisher,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream"
import type { ModConfigRow, ModEffort, ModEvent } from "../hooks/mod-protocol"
import {
  type ClaudeAgentStreamDeps,
  claudeAgentStreamCommands,
  createClaudeAgentStream,
} from "./agent-stream-claude"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import type { ChannelConnection } from "./channel-topics"
import {
  type ClaudeTranscriptFollower,
  followClaudeTranscriptEvents,
} from "./claude-transcript-events"
import { controlSubscription } from "./control-subscription"
import type { waitForTranscript } from "./legion-claim"
import type { PaneCardInbox } from "./legion-inbox"
import type { ModLink } from "./mod-link"

interface StepAnchor {
  readonly key: string
  position?: AgentStreamPosition
}

type ProjectedRow = [
  subject: string,
  message: Parameters<ClaudeAgentStreamDeps["record"]>[1],
  streaming: boolean,
  dispatchId: string | undefined,
  anchor: string | StepAnchor | undefined,
]

/** How long the live view waits for the mod to answer one of its reads (`$.session.model()`,
 *  `$.config.list()`, `$.command.list()`). Each is served out of the session's own memory, so a
 *  wait this long means the mod is gone rather than busy, and the header keeps its last values. */
const AGENT_STREAM_CALL_TIMEOUT_MS = 5_000

/** How the live view's warning for a read of the mod that failed begins. The thing it read and
 *  the failure's message follow it (`refreshSettings`, `refreshCommands`). */
export const LIVE_VIEW_READ_FAILED = "the live view could not read this session's "

/**
 * The most row ids this stream remembers having read, so a row that arrives twice is read once.
 *
 * The mod reports every row it appends itself, because Claude Code does not re-enter a mod's
 * own `session.append` hook for one (`../hooks/mod.ts`); a host that does fire that hook as
 * well would send the row twice, and the view would draw it twice and the session would read
 * the same `command` row twice (`./mod-session`). The two copies are a moment apart, so a few
 * hundred ids is past any window one could cross, and the record is bounded (`rememberBounded`)
 * rather than kept for the session's life.
 */
const AGENT_STREAM_SEEN_ROWS_MAX = 512

export interface AgentStreamOptions {
  /** The link to this session's Claude Code mod (`./mod-link`): its events are the conversation,
   *  and its `$` calls are what the header's two frames are built from. */
  readonly link: ModLink
  /** The session's own NATS connection: the frames go out on it, and the control subject is
   *  taken on it. The session's NATS user may already publish and subscribe to both. */
  readonly connection: ChannelConnection
  /** The session id the Agents page knows this session by, which both subjects name. */
  readonly sessionId: string
  /** The configuration directory and Claude's own id, which may differ from the Envoy id. */
  readonly transcript?: {
    readonly configDir: string
    readonly sessionId: string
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
  readonly paneCards?: Pick<PaneCardInbox, "take" | "move">
  readonly now?: () => number
  /** Where a failure that must not stop the session is written: the server's stderr, through its
   *  tell gate (`./stop-gates`), so a read the link's close at the stop ends says nothing. */
  readonly warn: (text: string) => void
  /**
   * Takes every event this stream reads, before the stream records it. The link's events have one
   * consumer and this is it, so whatever else needs them - the router of a person's messages, and
   * the turn tracking behind it - is handed them here. A proven pane card is not a candidate
   * for the Dispatch router's person-message match.
   */
  readonly observe?: (event: ModEvent, paneCard: boolean) => void
  /** The Dispatch message a row of the conversation is, which tags that row so the Agents page
   *  shows a person's own message once rather than beside its stored copy. */
  readonly tagFor?: (row: string) => string | undefined
  /** Whether a row of the `command` door is the echo row a `$.command.run` of this session's
   *  claimed (`./mod-session`, `runsCommandRow`), asked by the row's own id: the view draws
   *  nothing of it, since Claude Code echoes the command it ran rather than the one the person
   *  sent. The order below is what makes it answer for the row being recorded - `observe`
   *  hands the session each event before this stream records it. */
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

/**
 * Publish this session's conversation for the Agents page's live view (INFRA-1026).
 *
 * The mod's events become messages on the shared publisher (`./agent-stream-claude`), and this
 * answers the viewer's control subject the way every Oh My Pi session does (`packages/pi-envoy`,
 * `pumpAgentStreamControl`): a message that is neither `replay` nor `watch` is ignored, the
 * replay answer is taken before the message arms anything, so a bare replay from a client that
 * never attached a viewer gets an empty history, and every message runs inside a guard, since
 * one throw out of the iterator would leave the session deaf until the resubscribe.
 *
 * What differs from an Oh My Pi session is where the header's values come from. That host reads
 * its model, its levels and its commands out of its own memory; here they are three calls on the
 * mod, over a socket, which a session with no mod never answers. So a refresh is asked for and
 * not waited on: a control message is answered from what the mod said last, and a changed answer
 * reaches the viewer as its own frame a moment later. A session whose mod never connects
 * publishes no settings and no commands, and its conversation stays empty.
 */
export function startAgentStream(options: AgentStreamOptions): AgentStreamRunner {
  const { link, warn } = options
  const now = options.now ?? Date.now
  /** The id both subjects name now; it moves with the mod's own id after a `/clear`. */
  let session = options.sessionId
  let runtimeSession = options.followsSessionId
    ? session
    : (link.sessionId() ?? options.transcript?.sessionId)
  options.paneCards?.move(runtimeSession)
  let transcript: ClaudeTranscriptFollower | undefined
  /** One read-through at a time. Hold only projected rows, never the mod's raw events. */
  let journalRead: { readonly rows: ProjectedRow[]; full: boolean } | undefined
  let awaitsSessionEvent =
    !options.followsSessionId &&
    options.transcript !== undefined &&
    runtimeSession !== options.transcript.sessionId
  let lastStepTurn: string | undefined
  let lastStepIndex: number | undefined
  let stepAnchor: StepAnchor | undefined
  const positions = new Map<string, AgentStreamPosition>()
  const awaitingPosition = new Map<string, (string | StepAnchor)[]>()
  let order = 0
  const nextOrder = (): number => ++order
  /** The viewer's control subject, on the session's connection now (`./control-subscription`). */
  const control = controlSubscription({
    connection: options.connection,
    session: () => session,
    ...(options.admitted === undefined ? {} : { admitted: options.admitted }),
    ...(options.liveView === undefined ? {} : { liveView: options.liveView }),
    warn,
    answer: answerControl,
  })
  const publisher = new AgentStreamPublisher({
    now,
    publish: (subject, payload) => control.publish(subject, payload),
    ...(options.transcript === undefined ? {} : { nextOrder }),
  })
  const placeTarget = (target: string | StepAnchor, position: AgentStreamPosition): void => {
    if (typeof target === "string") {
      publisher.reposition(framesSubject(), target, position)
    } else if (target.position === undefined) {
      // A streamed step may have several response rows. Only the first match places it.
      target.position = position
      publisher.reposition(framesSubject(), target.key, position)
    }
  }
  const matchPosition = (uuid: string, target: string | StepAnchor): void => {
    const position = positions.get(uuid)
    if (position !== undefined) {
      placeTarget(target, position)
    } else {
      const waiting = awaitingPosition.get(uuid)
      if (waiting === undefined) {
        rememberBoundedEntry(awaitingPosition, uuid, [target], AGENT_STREAM_SEEN_ROWS_MAX)
      } else waiting.push(target)
    }
  }
  const publishRow = (
    subject: string,
    message: ProjectedRow[1],
    streaming: boolean,
    dispatchId: string | undefined,
    anchor: string | StepAnchor | undefined,
  ): void => {
    if (message.role === "event" && seenTranscriptRows.has(message.id)) return
    const position = typeof anchor === "string" ? positions.get(anchor) : anchor?.position
    if (
      publisher.record(subject, message, streaming, dispatchId, position) &&
      typeof anchor === "string" &&
      position === undefined
    ) {
      const key = agentStreamKey(message)
      if (key !== null) matchPosition(anchor, key)
    }
  }
  const stream = createClaudeAgentStream({
    isPane: options.isPane === true,
    now,
    record: (subject, message, streaming, dispatchId, source) => {
      let anchor: string | StepAnchor | undefined
      if (transcript !== undefined && source.at !== undefined && Number.isFinite(source.at)) {
        if (source.kind === "append") {
          anchor = source.uuid
        } else {
          if (stepAnchor === undefined) {
            const key = agentStreamKey(message)
            if (key !== null) stepAnchor = { key }
          }
          anchor = stepAnchor
        }
      }
      if (journalRead === undefined || journalRead.full) {
        publishRow(subject, message, streaming, dispatchId, anchor)
        return
      }
      journalRead.rows.push([subject, message, streaming, dispatchId, anchor])
      if (journalRead.rows.length === AGENT_STREAM_LIMITS.historyMessages) {
        // A slow disk must not grow this queue or hold new frames indefinitely.
        journalRead.full = true
        for (const row of journalRead.rows) publishRow(...row)
        journalRead.rows.length = 0
      }
    },
    ...(options.appendedRow === undefined ? {} : { appendedRow: options.appendedRow }),
    ...(options.runsCommandRow === undefined ? {} : { runsCommandRow: options.runsCommandRow }),
    ...(options.runsUnreadPrompt === undefined
      ? {}
      : { runsUnreadPrompt: options.runsUnreadPrompt }),
    ...(options.tagFor === undefined ? {} : { tagFor: options.tagFor }),
  })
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

  /** The rows this stream has read, newest last and bounded by `AGENT_STREAM_SEEN_ROWS_MAX`:
   *  what the duplicate guard below answers from. */
  const seenRows = new Set<string>()
  const seenTranscriptRows = new Set<string>()

  /** Whether this row has been read already, remembering it when it has not. Every event of the
   *  link passes here, which is the one place both readers below are behind. */
  const readTwice = (uuid: string): boolean => {
    if (seenRows.has(uuid)) return true
    rememberBounded(seenRows, uuid, AGENT_STREAM_SEEN_ROWS_MAX)
    return false
  }

  const framesSubject = (): string => agentStreamFramesSubject(session)

  const stopTranscript = (): void => {
    const owner = transcript
    transcript = undefined
    journalRead = undefined
    positions.clear()
    awaitingPosition.clear()
    stepAnchor = undefined
    owner?.stop()
  }

  const follow = (): void => {
    if (
      options.transcript === undefined ||
      runtimeSession === undefined ||
      options.liveView === false
    ) {
      return
    }
    const owner = followClaudeTranscriptEvents(
      options.transcript.configDir,
      runtimeSession,
      (uuid, sortAt) => {
        if (control.stopped || transcript !== owner) return undefined
        const kept = positions.get(uuid)
        if (kept !== undefined) return kept
        // Physically later rows get greater tie-breaks even when Claude's timestamp goes back.
        const position = { order: nextOrder(), sortAt }
        rememberBoundedEntry(positions, uuid, position, AGENT_STREAM_SEEN_ROWS_MAX)
        const waiting = awaitingPosition.get(uuid)
        if (waiting !== undefined) {
          awaitingPosition.delete(uuid)
          for (const target of waiting) placeTarget(target, position)
        }
        return position
      },
      ({ event, position }) => {
        if (control.stopped || transcript !== owner || seenTranscriptRows.has(event.id)) return
        rememberBounded(seenTranscriptRows, event.id, AGENT_STREAM_SEEN_ROWS_MAX)
        publisher.record(framesSubject(), event, false, undefined, position)
      },
      (rows) => {
        if (control.stopped || transcript !== owner) return
        for (const { event } of rows) {
          rememberBounded(seenTranscriptRows, event.id, AGENT_STREAM_SEEN_ROWS_MAX)
        }
        publisher.backfill(framesSubject(), rows)
      },
      warn,
      options.transcript.discover,
    )
    transcript = owner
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
        for (const row of read.rows) publishRow(...row)
      })
      .catch((error: unknown) => {
        if (journalRead === read) journalRead = undefined
        if (!control.stopped) {
          warn(`the live view could not read the journal head — ${messageFor(error)}`)
        }
      })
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
  ): string | undefined {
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
    const answer =
      request.type === "replay" && replying
        ? JSON.stringify(publisher.replay(forSession))
        : undefined
    const arming = !publisher.watched
    publisher.noteViewer()
    viewerAttached = true
    if (arming || reannounce) publisher.publishState(agentStreamFramesSubject(forSession))
    if (reannounce) {
      reannounce = false
      publisher.publishReplacement(agentStreamFramesSubject(forSession))
    }
    return answer
  }

  /** A `/clear` ends the conversation and the process goes on under `next`: the ring holds the
   *  previous one, and a viewer opening the new id must not be served it. */
  const moveTo = (next: string): void => {
    if (control.stopped || next === runtimeSession) return
    const sameSubject = !options.followsSessionId
    stopTranscript()
    runtimeSession = next
    options.paneCards?.move(next)
    if (options.followsSessionId) session = next
    seenTranscriptRows.clear()
    lastStepTurn = undefined
    lastStepIndex = undefined
    stream.reset()
    if (sameSubject) {
      publisher.replaceConversation(framesSubject())
      // The next watch also covers a viewer that did not receive the clearing frame.
      reannounce = true
      publishSettings()
    } else {
      publisher.reset()
      viewerAttached = false
      reannounce = false
      commandsRefreshedOnWatchAt = Number.NEGATIVE_INFINITY
      publishSettings()
      publishCommands()
    }
    // The old id's control subject goes at once, and the new id's is taken once the connection
    // may take it (`AgentStreamOptions.admitted`): a later `/clear` before then takes its own.
    if (options.followsSessionId) control.moved()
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

  const reading = (async (): Promise<void> => {
    for await (const event of link.events) {
      if (!primed) {
        primed = true
        refreshSettings()
        refreshCommands()
      }
      // A row that has been read already is read no second time, whoever sent it twice
      // (`AGENT_STREAM_SEEN_ROWS_MAX`).
      if (event.kind === "append" && readTwice(event.uuid)) continue
      if (event.kind === "model") model = event.model
      const paneCard =
        control.stopped || awaitsSessionEvent ? undefined : options.paneCards?.take(event)
      // The router tags ordinary rows before the stream records them, including a person's
      // SDK prompt carrying the same words as a card.
      options.observe?.(event, paneCard !== undefined)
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
        stepAnchor = undefined
      }
      if (event.kind === "turn-start" || event.kind === "turn-complete") stepAnchor = undefined
      if (
        event.kind === "append" &&
        event.door === "response" &&
        stepAnchor !== undefined &&
        stepAnchor.position === undefined
      ) {
        matchPosition(event.uuid, stepAnchor)
      }
      const runtimeDelivery =
        paneCard !== undefined ||
        (event.kind === "append" &&
          event.door === "delivery" &&
          event.origin.kind !== "composer" &&
          event.origin.kind !== "peer")
      // Read through an already-followed file before a response or delivery is drawn. Only the
      // projected frames wait; the next event still reaches the input router immediately.
      if (firstStep || runtimeDelivery) readThrough()
      if (event.kind === "append" && seenTranscriptRows.has(event.uuid)) continue
      stream.record(framesSubject(), event, paneCard)
      // A step is the one event that can change the thinking level, and the model event is the
      // mod's own report of a model change: neither is worth a read of the mod to notice.
      if (event.kind === "step" || event.kind === "model") publishSettings()
    }
  })()
  void reading
    .finally(() => {
      try {
        if (!control.stopped && journalRead !== undefined) {
          for (const row of journalRead.rows) publishRow(...row)
        }
      } finally {
        stopTranscript()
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
      options.paneCards?.move(undefined)
    },
    useConnection(next: ChannelConnection): void {
      // A NATS reconnection changes where a frame goes, not which Claude transcript owns it.
      reannounce = true
      control.useConnection(next)
    },
    sessionAdopted(previous: string, next: string): void {
      if (options.followsSessionId && session === previous) {
        awaitsSessionEvent = false
        moveTo(next)
      }
    },
  }
}

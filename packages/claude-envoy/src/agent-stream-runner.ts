// The Agents page's live view of one Claude Code session (INFRA-1026): the mod's events as the
// conversation, the two header frames read off the mod's own `$` calls, and the control subject a
// viewer takes this session on. It is driven by the channel server (`./envoy-channel-server`),
// which gives it the link and the session's NATS connection, and it reaches nothing of that
// server's: a subject is a string, and every collaborator arrives as an option.
import {
  AGENT_STREAM_WATCH_INTERVAL_MS,
  type AgentStreamCommand,
  type AgentStreamControlMessage,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ModConfigRow, ModEffort, ModEvent } from "../hooks/mod-protocol"
import { claudeAgentStreamCommands, createClaudeAgentStream } from "./agent-stream-claude"
import { rememberBounded } from "./bounded-set"
import type { ChannelConnection } from "./channel-topics"
import { type ClaudeTranscript, createClaudeTranscript } from "./claude-transcript"
import { controlSubscription } from "./control-subscription"
import type { ModLink } from "./mod-link"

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
  /** The native Claude session, which can differ from the Envoy route under an override. */
  readonly transcript?: { readonly configDir: string; readonly sessionId: string }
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
  readonly now?: () => number
  /** Where a failure that must not stop the session is written: the server's stderr, through its
   *  tell gate (`./stop-gates`), so a read the link's close at the stop ends says nothing. */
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
  /** Whether a row is the row one message this session was handed became (`./mod-session`,
   *  `appendedRow`), asked by the row's own id: the one `isMeta` row the view draws, since a
   *  card appended into the turn running is such a row and nothing else. Answered for the row
   *  being recorded by the same order `runsCommandRow` relies on — the session takes the row's
   *  event and claims it there, before the view records that event
   *  (`./envoy-channel-server`). The claim rides on that event rather than on the answer of the
   *  call that wrote the row, because the two cross: the mod holds an event behind a post
   *  already in flight while a call's result goes out on a fetch of its own, so either can land
   *  first (`../hooks/mod.ts`, `flush`). */
  readonly appendedRow?: (row: string) => boolean
}

export interface AgentStreamRunner {
  /** Stop answering the control subject. The mod's events end with the link itself. */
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
 * answers the viewer's control subject the way Oh My Pi does. History never arms a viewer, and a
 * replay from a client that never attached a viewer gets an empty history before arming it.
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
  let connection = options.connection
  let nativeSession = options.transcript?.sessionId
  let transcript: ClaudeTranscript | undefined
  let restored = false
  let transcriptPriorTo = 0
  let restoring: Promise<boolean> | undefined
  /** The viewer's control subject, on the session's connection now (`./control-subscription`). */
  const control = controlSubscription({
    connection,
    session: () => session,
    ...(options.admitted === undefined ? {} : { admitted: options.admitted }),
    ...(options.liveView === undefined ? {} : { liveView: options.liveView }),
    warn,
    answer: answerControl,
    history: async (request, forSession) => {
      const page = await publisher.history(forSession, request.before)
      return page === undefined ? undefined : JSON.stringify(page)
    },
  })
  const publisher = new AgentStreamPublisher({
    now,
    publish: (subject, payload) => control.publish(subject, payload),
  })
  const stream = createClaudeAgentStream({
    isPane: options.isPane === true,
    now,
    publisher,
    noteRow: (row) => transcript?.noteRow(row),
    ...(options.appendedRow === undefined ? {} : { appendedRow: options.appendedRow }),
    ...(options.runsCommandRow === undefined ? {} : { runsCommandRow: options.runsCommandRow }),
    ...(options.runsUnreadPrompt === undefined
      ? {}
      : { runsUnreadPrompt: options.runsUnreadPrompt }),
    ...(options.tagFor === undefined ? {} : { tagFor: options.tagFor }),
  })

  function attachTranscript(changed = false): void {
    restored = false
    restoring = undefined
    transcript = undefined
    if (
      options.transcript === undefined ||
      nativeSession === undefined ||
      options.liveView === false
    ) {
      return
    }
    if (!options.followsSessionId) {
      publisher.setConversation(agentStreamFramesSubject(session), nativeSession, changed)
    }
    transcriptPriorTo = now()
    transcript = createClaudeTranscript({
      appendMessages: stream.appendMessages,
      canShowNativeAppend: stream.canShowNativeAppend,
      configDir: options.transcript.configDir,
      sessionId: nativeSession,
      ...(options.tagFor === undefined ? {} : { tagFor: options.tagFor }),
      warn,
    })
    publisher.attachHistory(session, transcript)
  }
  attachTranscript()

  function restoreTranscript(): Promise<boolean> | undefined {
    const reader = transcript
    if (reader === undefined || restored) return undefined
    if (restoring !== undefined) return restoring
    const priorTo = transcriptPriorTo
    const current = (): boolean => !control.stopped && restoring === attempt
    const attempt: Promise<boolean> = reader
      .read()
      .then(async (read) => {
        if (read === undefined || !current()) return false
        // The mod reports current-process rows itself. A read racing its event queue must not
        // restore a just-written response before the mod establishes its live identity.
        const applied = await publisher.restoreHistory(read, priorTo, current)
        if (!applied || !current()) return false
        restored = true
        return true
      })
      .catch((error: unknown) => {
        if (current()) warn(`${LIVE_VIEW_READ_FAILED}transcript — ${messageFor(error)}`)
        return false
      })
      .finally(() => {
        if (restoring === attempt) restoring = undefined
      })
    restoring = attempt
    return attempt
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
  /** Whether the mod has said anything at all, which is when its reads are first worth making. */
  let primed = false

  /** The rows this stream has read, newest last and bounded by `AGENT_STREAM_SEEN_ROWS_MAX`:
   *  what the duplicate guard below answers from. */
  const seenRows = new Set<string>()

  /** Whether this row has been read already, remembering it when it has not. Every event of the
   *  link passes here, which is the one place both readers below are behind. */
  const readTwice = (uuid: string): boolean => {
    if (seenRows.has(uuid)) return true
    rememberBounded(seenRows, uuid, AGENT_STREAM_SEEN_ROWS_MAX)
    return false
  }

  const framesSubject = (): string => agentStreamFramesSubject(session)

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
    const bare = wantsReplay && arming ? JSON.stringify(publisher.replay(forSession)) : undefined
    publisher.noteViewer()
    viewerAttached = true
    const reader = transcript
    const attempt = restoreTranscript()
    if (arming) publisher.publishState(agentStreamFramesSubject(forSession))
    if (!wantsReplay || arming) return bare
    if (attempt === undefined) return JSON.stringify(publisher.replay(forSession))
    return attempt.then((ok) => {
      // A /clear can change the native session without changing the control subject.
      if (transcript !== reader) return undefined
      const replay = publisher.replay(forSession)
      if (!ok && replay.earlier === null) {
        // The ring has no cursor, but a failed restore cannot say there are no earlier turns.
        const { earlier: _, ...ring } = replay
        return JSON.stringify(ring)
      }
      return JSON.stringify(replay)
    })
  }

  /** A `/clear` ends the conversation and the process goes on under `next`: the ring holds the
   *  previous one, and a viewer opening the new id must not be served it. */
  const moveTo = (next: string): void => {
    if (control.stopped) return
    const movesRoute = options.followsSessionId && next !== session
    const movesTranscript = options.transcript !== undefined && next !== nativeSession
    if (!movesRoute && !movesTranscript) return
    if (movesRoute) session = next
    if (movesTranscript) nativeSession = next
    if (movesRoute) publisher.reset()
    else publisher.resetConversation()
    stream.reset()
    attachTranscript(!movesRoute)
    seenRows.clear()
    if (!movesRoute) return
    viewerAttached = false
    commandsRefreshedOnWatchAt = Number.NEGATIVE_INFINITY
    // `reset` dropped the two header frames with the conversation; what the mod already said
    // still holds, so they are put back under the new id rather than read again.
    publishSettings()
    publishCommands()
    // The old id's control subject goes at once, and the new id's is taken once the connection
    // may take it (`AgentStreamOptions.admitted`): a later `/clear` before then takes its own.
    control.moved()
  }
  // The mod's report moves the stream between the conversation's own events. The id the link
  // reported before this listener joined is not read: it can be older than `options.sessionId`,
  // the id the server had adopted when the stream started.
  link.onSessionId(moveTo)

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
      // Before the stream records it: an event can be the row a person's message turned out to
      // be, and that row is tagged with the message it is.
      options.observe?.(event)
      stream.record(framesSubject(), event)
      // A step is the one event that can change the thinking level, and the model event is the
      // mod's own report of a model change: neither is worth a read of the mod to notice.
      if (event.kind === "step" || event.kind === "model") publishSettings()
    }
  })()
  void reading.catch((error: unknown) => {
    warn(`the live view stopped reading this session's events — ${messageFor(error)}`)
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
    },
    useConnection(next: ChannelConnection): void {
      if (connection !== next) {
        connection = next
        restoring = undefined
      }
      control.useConnection(next)
    },
    sessionAdopted(previous: string, next: string): void {
      if (session === previous) moveTo(next)
    },
  }
}

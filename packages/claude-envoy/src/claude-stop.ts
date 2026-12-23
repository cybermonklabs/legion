import { randomUUID } from "node:crypto"
import { messageFor } from "@legion/envoy-client/errors"
import type { ModWithdrawal } from "../hooks/mod-protocol"
import { type BridgeStopOutcome, type BridgeTurn, stopTurn, watchTurns } from "./legion-inbox"
import type { ModStopSession } from "./mod-session"
import type { TmuxPaneInput } from "./session-title"

const TMUX_STOP_MS = 3_000
/** The bound of a tmux stop's whole answer, inside the live view route's 5 s: what is left of it
 *  after `TMUX_STOP_MS` is the time the mod has to say it committed the withdrawal anyway. */
const TMUX_ANSWER_MS = 4_000
const NOT_TAKEN = "Claude Code did not end the turn after the interrupt; the turn runs on."
export const NO_CLAUDE_STOP_PATH =
  "this Claude Code session has no verified tmux pane and is not behind the Legion bridge"

export type ClaudeStopOutcome =
  | {
      readonly outcome: "stopped"
      readonly withdrawn: readonly string[]
      readonly withdrawn_attempts?: readonly (number | null)[]
    }
  | { readonly outcome: "nothing" }
  /** The turn stopped, and the Stop's records were on disk only past its switch point, after
   *  which Dispatch may no longer take its answer (`StopQueueMark.finish`): no answer goes out. */
  | { readonly outcome: "late" }
  | { readonly outcome: "cannot_stop"; readonly reason: string }

export type ClaudeStopCapability =
  | { readonly stoppable: true; readonly path: "bridge" | "tmux" }
  | { readonly stoppable: false; readonly reason: string }

/** One recorded withdrawal. Only an unread row named by the mod can lack an attempt. */
export interface StopWithdrawal {
  readonly id: string
  readonly attempt?: number
}

function stoppedOutcome(withdrawals: readonly StopWithdrawal[]): ClaudeStopOutcome {
  return {
    outcome: "stopped",
    withdrawn: withdrawals.map(({ id }) => id),
    withdrawn_attempts: withdrawals.map(({ attempt }) => attempt ?? null),
  }
}

/** One press's snapshot of person messages still waiting in the channel queue. */
export interface StopQueueMark {
  /** Captured attempts, in delivery order, after their admission decisions are known. */
  ids?(): Promise<readonly StopWithdrawal[]>
  /** Resolves a mod-withdrawn row to the attempt handed to it, apart from the armed waiting ones. */
  modWithdrawal?(id: string): StopWithdrawal
  /** Releases the marks at once. `stopped` is undefined where the turn did not stop; where it
   *  did, it holds the ids the stop's own answer named, and the captured messages are withdrawn
   *  too. `named` are the rows the host withdrew itself (the mod's note of the unread rows it
   *  withdrew), each resolved to its handed attempt apart from the armed waiting ones where one
   *  attempt accounts for it (`modWithdrawal`). The note keeps no record the write path reads, so
   *  this queue records the withdrawal of each such attempt, as it records the others, and the
   *  answer names the attempt once that record is on disk; a row no attempt accounts for is named
   *  as given, by Dispatch's newest-attempt rule. Any other id of `stopped` not covered by a
   *  captured or restored withdrawal record is a Send the Legion bridge withdrew. This queue
   *  records it, since the bridge keeps none. Resolves once every record of the Stop is on disk, a
   *  save that fails going again until one lands, to the withdrawals the answer names:
   *  the host's rows first, then the bridge's, the captured and the restored ones. One message id
   *  can name both a mod-withdrawn row and a different captured or restored attempt. The answer
   *  holds at most `AGENT_STREAM_LIMITS.withdrawnMessages` entries, not distinct message ids. The
   *  stop answers only then, since Dispatch marks Not run every attempt the answer names. Each
   *  withdrawal the answer leaves out is answered with the Stop's error reply instead, a host's
   *  row among them, whose write may be recorded or confirmed. Where the records are on disk only
   *  past the Stop's switch point (`StopAnswerSwitch`), it resolves to undefined: the stop sends
   *  no answer, and each withdrawal is answered with the Stop's error reply. An unidentifiable
   *  bridge ID rejects after settling known withdrawals as unnamed. */
  finish(
    stopped: readonly string[] | undefined,
    named?: readonly StopWithdrawal[],
  ): Promise<readonly StopWithdrawal[] | undefined>
}

export interface ClaudeStop {
  readonly capability: ClaudeStopCapability
  stopTurn(turn: string): Promise<ClaudeStopOutcome>
  /** Reports turn and capability changes. Undefined means the watch has no current state.
   * Returns a disposer. */
  readonly watchTurns?: (report: (turn: BridgeTurn | undefined) => void) => () => void
}

export interface ClaudeStopHost {
  readonly inboxSocket: string | undefined
  readonly stopSocket: string | undefined
  readonly tmux?: { readonly pane: TmuxPaneInput; readonly mod: ModStopSession }
  /** The bridge's result, delivered once per stop, not once per joined caller. */
  readonly bridgeSettled?: (outcome: BridgeStopOutcome["outcome"]) => void
}

export function bridgeSupportsStop(host: ClaudeStopHost): boolean {
  return host.inboxSocket !== undefined && host.inboxSocket === host.stopSocket
}

interface ClaudeStopOptions extends ClaudeStopHost {
  readonly sessionId: () => string
  readonly markWaiting: (turn: string) => StopQueueMark
  readonly log: (line: string) => void
  readonly signal?: AbortSignal | undefined
}

/** The channel server's turn stop, separate from the server's own shutdown. */
export function createClaudeStop(host: ClaudeStopOptions): ClaudeStop {
  const { inboxSocket, signal } = host
  if (inboxSocket === undefined && host.tmux !== undefined) return tmuxStop(host, host.tmux)
  const log = (
    session: string,
    turn: string,
    outcome: ClaudeStopOutcome["outcome"] | "not_taken",
    withdrawn: readonly string[],
    began: number,
  ): void => {
    const ms = Math.round(performance.now() - began)
    host.log(
      `envoy-channel: stop ${JSON.stringify({ session, path: "bridge", turn, outcome, withdrawn, ms })}\n`,
    )
  }

  if (inboxSocket === undefined || !bridgeSupportsStop(host)) {
    const reason =
      inboxSocket === undefined
        ? NO_CLAUDE_STOP_PATH
        : "this Legion bridge does not advertise Stop for its inbox socket"
    return {
      capability: { stoppable: false, reason },
      stopTurn() {
        return Promise.resolve({ outcome: "cannot_stop", reason })
      },
    }
  }

  const inFlight = new Map<string, Promise<ClaudeStopOutcome>>()
  const run = async (turn: string): Promise<ClaudeStopOutcome> => {
    const began = performance.now()
    const session = host.sessionId()
    const marked = host.markWaiting(turn)
    let result: BridgeStopOutcome
    try {
      result = await stopTurn(inboxSocket, turn, signal)
    } catch (error) {
      void marked.finish(undefined)
      log(session, turn, "cannot_stop", [], began)
      return { outcome: "cannot_stop", reason: messageFor(error) }
    }
    // The answer names a Send the bridge withdrew only once the queue's record of its withdrawal
    // is on disk, since the bridge keeps none: Dispatch marks Not run every message it names.
    let withdrawals: readonly StopWithdrawal[] | undefined
    try {
      withdrawals = await marked.finish(result.outcome === "stopped" ? result.withdrawn : undefined)
    } catch (error) {
      host.bridgeSettled?.(result.outcome)
      log(session, turn, "cannot_stop", [], began)
      return { outcome: "cannot_stop", reason: messageFor(error) }
    }
    host.bridgeSettled?.(result.outcome)
    if (result.outcome === "stopped") {
      if (withdrawals === undefined) {
        log(session, turn, "late", [], began)
        return { outcome: "late" }
      }
      const outcome = stoppedOutcome(withdrawals)
      log(
        session,
        turn,
        result.outcome,
        withdrawals.map(({ id }) => id),
        began,
      )
      return outcome
    }
    log(session, turn, result.outcome, [], began)
    if (result.outcome === "nothing") return { outcome: "nothing" }
    return {
      outcome: "cannot_stop",
      reason: NOT_TAKEN,
    }
  }

  return {
    capability: { stoppable: true, path: "bridge" },
    stopTurn(turn) {
      const pending = inFlight.get(turn)
      if (pending !== undefined) return pending
      const started = run(turn).finally(() => {
        inFlight.delete(turn)
      })
      inFlight.set(turn, started)
      return started
    },
    watchTurns: (report) => watchTurns(inboxSocket, report, signal),
  }
}

/** A committed withdrawal's answer: the error that kept its note out, or the ids it withdrew. */
function withdrawalOutcome(stop: ModWithdrawal): ClaudeStopOutcome {
  return stop.error === undefined
    ? { outcome: "stopped", withdrawn: stop.withdrawn }
    : { outcome: "cannot_stop", reason: stop.error }
}

function tmuxStop(host: ClaudeStopOptions, tmux: NonNullable<ClaudeStopHost["tmux"]>): ClaudeStop {
  const { mod, pane } = tmux
  const inFlight = new Map<string, Promise<ClaudeStopOutcome>>()
  const watchers = new Set<(turn: BridgeTurn | undefined) => void>()
  let current: BridgeTurn | undefined
  let turnRevision = 0
  let interactive = false
  const unverified = "this session's tmux pane has not been verified"
  let paneReason: string | undefined = unverified
  let paneCheck = 0
  const update = (turn: BridgeTurn | undefined): void => {
    current = turn
    for (const report of watchers) report(current)
  }
  const verifyPane = (): void => {
    const check = ++paneCheck
    const checked = (reason?: string): void => {
      if (check !== paneCheck) return
      paneReason = reason
      update(current)
    }
    void pane.verify().then(
      () => checked(),
      (error: unknown) => checked(messageFor(error)),
    )
  }
  const dispose = mod.watchStopEvents((event) => {
    turnRevision += 1
    switch (event.kind) {
      case "state":
        interactive = event.state?.interactive === true
        paneCheck += 1
        paneReason = unverified
        update(
          event.state === undefined
            ? undefined
            : event.state.turnId === undefined
              ? { running: false }
              : { running: true, turn: event.state.turnId },
        )
        if (interactive) verifyPane()
        break
      case "hello":
        interactive = event.interactive
        update(current)
        if (interactive) verifyPane()
        break
      case "turn-start":
        update({ running: true, turn: event.turnId })
        if (interactive) verifyPane()
        break
      case "turn-complete":
        if (current?.running === true && current.turn === event.turnId) update({ running: false })
    }
  })
  host.signal?.addEventListener("abort", dispose, { once: true })

  const run = async (turn: string): Promise<ClaudeStopOutcome> => {
    const start = performance.now()
    const session = host.sessionId()
    const revision = turnRevision
    const marked = host.markWaiting(turn)
    const token = randomUUID()
    const began = Date.now()
    const deadline = began + TMUX_STOP_MS
    const answerBy = began + TMUX_ANSWER_MS
    const clock = new AbortController()
    const signal =
      host.signal === undefined ? clock.signal : AbortSignal.any([clock.signal, host.signal])
    const expired = Promise.withResolvers<ClaudeStopOutcome>()
    const timer = setTimeout(() => {
      clock.abort()
      expired.resolve({ outcome: "cannot_stop", reason: NOT_TAKEN })
    }, TMUX_STOP_MS)
    const remaining = (): number => Math.max(1, deadline - Date.now())
    const completion = Promise.withResolvers<ClaudeStopOutcome>()
    let armRequested = false
    /** The waiting messages the armed withdrawal names, which the mod's commit names back. */
    let armedWaiting: readonly StopWithdrawal[] = []
    /** The messages the mod held an unread row of when the Stop armed it. */
    let unreadRows: readonly string[] = []
    /** The messages whose rows the mod's committed withdrawal says its note withdrew; undefined
     *  where no commit was taken, or its mod does not say (`ModWithdrawal.rows`). */
    let committedRows: readonly string[] | undefined
    const committed = (stop: ModWithdrawal): ClaudeStopOutcome => {
      committedRows = stop.rows
      return withdrawalOutcome(stop)
    }
    let keyAttempted = false
    let ended = false
    const unwatch = mod.watchStopEvents((event) => {
      if (event.kind !== "turn-complete" || event.turnId !== turn) return
      ended = true
      if (!keyAttempted || event.stopReason !== "aborted" || event.stop?.token !== token) {
        completion.resolve({ outcome: "nothing" })
      } else {
        completion.resolve(committed(event.stop))
      }
    })
    const stillCurrent = (): boolean =>
      !ended &&
      !signal.aborted &&
      Date.now() < deadline &&
      revision === turnRevision &&
      session === host.sessionId()
    const send = async (): Promise<ClaudeStopOutcome> => {
      if (!mod.connected()) throw new Error("this session has no reachable Claude Code mod")
      const state = await mod.stopState(remaining())
      if (!state.interactive) throw new Error("the Claude Code session is not interactive")
      if (state.turnId !== turn || ended) return { outcome: "nothing" }
      unreadRows = state.unread
      armedWaiting = (await marked.ids?.()) ?? []
      const sent = await pane.key(
        "Escape",
        {
          ready: async () => {
            if (!stillCurrent()) return false
            armRequested = true
            const armed = await mod.armStop(
              { turnId: turn, token, deadline, waiting: armedWaiting.map(({ id }) => id) },
              remaining(),
            )
            return armed && stillCurrent()
          },
          current: stillCurrent,
          beforeWrite: () => {
            keyAttempted = true
          },
        },
        signal,
      )
      return sent ? await completion.promise : { outcome: "nothing" }
    }
    let outcome: ClaudeStopOutcome
    try {
      outcome = await Promise.race([send(), expired.promise])
    } catch (error) {
      outcome = ended
        ? await completion.promise
        : { outcome: "cannot_stop", reason: messageFor(error) }
    } finally {
      clock.abort()
      clearTimeout(timer)
      unwatch()
    }
    // The mod commits a withdrawal at a turn's end before the deadline, and sends the event only
    // once the note is appended, which can be after this server stopped waiting. So an armed
    // withdrawal is cancelled before the answer, and a commit the mod already made is answered
    // as its `turn-complete` would have been. A cancel the mod has not answered within the
    // answer's bound leaves the outcome as it stands.
    if (outcome.outcome !== "stopped" && armRequested) {
      const answer = await mod.cancelStop(token, Math.max(1, answerBy - Date.now()))
      if (answer !== undefined) outcome = committed(answer)
    }
    // The mod names both the rows its note withdrew and the waiting messages it was armed with by
    // message id, and names the rows apart (`ModWithdrawal.rows`): an id that is no such row names
    // only its armed attempts, which `finish` names from the queue's records, and a prompt Claude
    // Code holds is not a row the mod can withdraw. A mod that does not name its rows leaves the
    // unread rows of the Stop's snapshot to say, though a row can leave the watch or join it after
    // that snapshot. An older reserved attempt and a retry's row can share an id, so a row
    // resolves to an attempt handed to the mod apart from the armed ones (`modWithdrawal`).
    const named =
      outcome.outcome === "stopped"
        ? outcome.withdrawn
            .filter((id) =>
              committedRows === undefined
                ? !armedWaiting.some((entry) => entry.id === id) || unreadRows.includes(id)
                : committedRows.includes(id),
            )
            .map((id) => marked.modWithdrawal?.(id) ?? { id })
        : []
    const recorded = await marked.finish(
      outcome.outcome === "stopped" ? outcome.withdrawn : undefined,
      named,
    )
    if (outcome.outcome === "stopped") {
      outcome = recorded === undefined ? { outcome: "late" } : stoppedOutcome(recorded)
    }
    const result =
      outcome.outcome === "cannot_stop" && outcome.reason === NOT_TAKEN
        ? "not_taken"
        : outcome.outcome
    const withdrawn = outcome.outcome === "stopped" ? outcome.withdrawn : []
    const ms = Math.round(performance.now() - start)
    host.log(
      `envoy-channel: stop ${JSON.stringify({ session, path: "tmux", turn, outcome: result, withdrawn, ms })}\n`,
    )
    return outcome
  }
  return {
    get capability(): ClaudeStopCapability {
      if (!mod.connected()) {
        return { stoppable: false, reason: "this session has no reachable Claude Code mod" }
      }
      if (!interactive) {
        return { stoppable: false, reason: "the mod has not reported an interactive session" }
      }
      return paneReason === undefined
        ? { stoppable: true, path: "tmux" }
        : { stoppable: false, reason: paneReason }
    },
    watchTurns(report) {
      watchers.add(report)
      report(current)
      return () => {
        watchers.delete(report)
      }
    },
    stopTurn(turn) {
      const existing = inFlight.get(turn)
      if (existing !== undefined) return existing
      const started = run(turn).finally(() => inFlight.delete(turn))
      inFlight.set(turn, started)
      return started
    },
  }
}

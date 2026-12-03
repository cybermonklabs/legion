import { messageFor } from "@legion/envoy-client/errors"
import { type BridgeStopOutcome, type BridgeTurn, stopTurn, watchTurns } from "./legion-inbox"

export type ClaudeStopOutcome =
  | { readonly outcome: "stopped"; readonly withdrawn: readonly string[] }
  | { readonly outcome: "nothing" }
  | { readonly outcome: "cannot_stop"; readonly reason: string }

export type ClaudeStopCapability =
  | { readonly stoppable: true; readonly path: "bridge" }
  | { readonly stoppable: false; readonly reason: string }

/** One press's snapshot of person messages still waiting in the channel queue. */
export interface StopQueueMark {
  /** Releases the marks, withdrawing the captured messages only if the turn stopped. */
  finish(stopped: boolean): readonly string[]
}

export interface ClaudeStop {
  readonly capability: ClaudeStopCapability
  stopTurn(turn: string): Promise<ClaudeStopOutcome>
  /** When supported, opens a watch and returns its disposer. Undefined updates mean the watch
   * lost its state, not that the bridge reported idle. */
  readonly watchTurns?: (report: (turn: BridgeTurn | undefined) => void) => () => void
}

export interface ClaudeStopHost {
  readonly inboxSocket: string | undefined
  readonly stopSocket: string | undefined
  /** The bridge's result, delivered once per stop, not once per joined caller. */
  readonly bridgeSettled?: (outcome: BridgeStopOutcome["outcome"]) => void
}

export function bridgeSupportsStop(host: ClaudeStopHost): boolean {
  return host.inboxSocket !== undefined && host.inboxSocket === host.stopSocket
}

/** The channel server's turn stop, separate from the server's own shutdown. */
export function createClaudeStop(
  host: ClaudeStopHost & {
    readonly sessionId: () => string
    readonly markWaiting: () => StopQueueMark
    readonly log: (line: string) => void
    readonly signal?: AbortSignal | undefined
  },
): ClaudeStop {
  const { inboxSocket, signal } = host
  const log = (
    session: string,
    turn: string,
    outcome: ClaudeStopOutcome["outcome"] | "not_taken",
    withdrawn: readonly string[],
    began: number,
  ): void => {
    const ms = Math.round(performance.now() - began)
    host.log(
      `envoy-channel: stop ${JSON.stringify({ session, path: "bridge", turn, outcome, withdrawn, ms })}`,
    )
  }

  if (inboxSocket === undefined || !bridgeSupportsStop(host)) {
    const reason =
      inboxSocket === undefined
        ? "this Claude Code session is not behind the Legion bridge"
        : "this Legion bridge does not advertise Stop for its inbox socket"
    return {
      capability: { stoppable: false, reason },
      stopTurn(turn) {
        if (inboxSocket !== undefined) {
          log(host.sessionId(), turn, "cannot_stop", [], performance.now())
        }
        return Promise.resolve({ outcome: "cannot_stop", reason })
      },
    }
  }

  const inFlight = new Map<string, Promise<ClaudeStopOutcome>>()
  const run = async (turn: string): Promise<ClaudeStopOutcome> => {
    const began = performance.now()
    const session = host.sessionId()
    const marked = host.markWaiting()
    let result: BridgeStopOutcome
    try {
      result = await stopTurn(inboxSocket, turn, signal)
    } catch (error) {
      marked.finish(false)
      log(session, turn, "cannot_stop", [], began)
      return { outcome: "cannot_stop", reason: messageFor(error) }
    }
    const waiting = marked.finish(result.outcome === "stopped")
    host.bridgeSettled?.(result.outcome)
    if (result.outcome === "stopped") {
      const ids = new Set(result.withdrawn)
      for (const id of waiting) ids.add(id)
      const withdrawn = [...ids]
      log(session, turn, result.outcome, withdrawn, began)
      return { outcome: "stopped", withdrawn }
    }
    log(session, turn, result.outcome, [], began)
    if (result.outcome === "nothing") return { outcome: "nothing" }
    return {
      outcome: "cannot_stop",
      reason: "Claude Code did not end the turn after the interrupt; the turn runs on.",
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

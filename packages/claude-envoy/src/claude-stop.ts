import { randomUUID } from "node:crypto"
import { messageFor } from "@legion/envoy-client/errors"
import type { ModWithdrawal } from "../hooks/mod-protocol"
import type { ModStopSession } from "./mod-session"
import type { TmuxPaneInput } from "./session-title"

const TMUX_STOP_MS = 3_000
const TMUX_ANSWER_MS = 4_000
const NOT_TAKEN = "Claude Code did not end the turn after the interrupt; the turn runs on."
export const NO_CLAUDE_STOP_PATH =
  "this Claude Code session has no verified tmux pane and is not behind the Legion bridge"

export type ClaudeTurn =
  | { readonly running: false }
  | { readonly running: true; readonly turn: string }

export type ClaudeStopOutcome =
  | { readonly outcome: "stopped"; readonly withdrawn: readonly string[] }
  | { readonly outcome: "nothing" }
  | { readonly outcome: "cannot_stop"; readonly reason: string }

export type ClaudeStopCapability =
  | { readonly stoppable: true; readonly path: "tmux" }
  | { readonly stoppable: false; readonly reason: string }

export interface StopQueueMark {
  ids?(): Promise<readonly string[]>
  noteRefused?(): void
  finish(stopped: readonly string[] | undefined): readonly string[]
}

export interface ClaudeStop {
  readonly capability: ClaudeStopCapability
  stopTurn(turn: string): Promise<ClaudeStopOutcome>
  readonly watchTurns?: (report: (turn: ClaudeTurn | undefined) => void) => () => void
}

export interface ClaudeStopHost {
  readonly tmux?: { readonly pane: TmuxPaneInput; readonly mod: ModStopSession }
}

interface ClaudeStopOptions extends ClaudeStopHost {
  readonly sessionId: () => string
  readonly markWaiting: () => StopQueueMark
  readonly log: (line: string) => void
  readonly signal?: AbortSignal | undefined
}

export function createClaudeStop(host: ClaudeStopOptions): ClaudeStop {
  if (host.tmux !== undefined) return tmuxStop(host, host.tmux)
  return {
    capability: { stoppable: false, reason: NO_CLAUDE_STOP_PATH },
    stopTurn() {
      return Promise.resolve({ outcome: "cannot_stop", reason: NO_CLAUDE_STOP_PATH })
    },
  }
}

function tmuxStop(host: ClaudeStopOptions, tmux: NonNullable<ClaudeStopHost["tmux"]>): ClaudeStop {
  const { mod, pane } = tmux
  const inFlight = new Map<string, Promise<ClaudeStopOutcome>>()
  const watchers = new Set<(turn: ClaudeTurn | undefined) => void>()
  let current: ClaudeTurn | undefined
  let turnRevision = 0
  let interactive = false
  const unverified = "this session's tmux pane has not been verified"
  let paneReason: string | undefined = unverified
  let paneCheck = 0
  let paneCheckOut = false
  const update = (turn: ClaudeTurn | undefined): void => {
    current = turn
    for (const report of watchers) report(current)
  }
  const verifyPane = (): void => {
    const check = ++paneCheck
    paneCheckOut = true
    const checked = (reason?: string): void => {
      if (check !== paneCheck) return
      paneCheckOut = false
      paneReason = reason
      update(current)
    }
    void pane.verify().then(
      () => checked(),
      (error: unknown) => checked(messageFor(error)),
    )
  }
  const dispose = mod.watchStopEvents((event) => {
    if (
      event.kind === "state" &&
      interactive &&
      event.state.interactive &&
      (current?.running === true
        ? current.turn === event.state.turnId
        : current?.running === false && event.state.turnId === undefined)
    ) {
      if (paneReason !== undefined && !paneCheckOut) verifyPane()
      update(current)
      return
    }
    turnRevision += 1
    switch (event.kind) {
      case "state":
        interactive = event.state.interactive
        paneCheck += 1
        paneReason = unverified
        update(
          event.state.turnId === undefined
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
    const marked = host.markWaiting()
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
    const withdrawalOutcome = (stop: ModWithdrawal): ClaudeStopOutcome => {
      if (stop.error === undefined) return { outcome: "stopped", withdrawn: stop.withdrawn }
      marked.noteRefused?.()
      return { outcome: "cannot_stop", reason: stop.error }
    }
    let armRequested = false
    let keyAttempted = false
    let ended = false
    const unwatch = mod.watchStopEvents((event) => {
      if (event.kind !== "turn-complete" || event.turnId !== turn) return
      ended = true
      if (!keyAttempted || event.stopReason !== "aborted" || event.stop?.token !== token) {
        completion.resolve({ outcome: "nothing" })
      } else {
        completion.resolve(withdrawalOutcome(event.stop))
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
      if (!interactive) throw new Error("the Claude Code session is not interactive")
      if (current?.running !== true || current.turn !== turn || ended) return { outcome: "nothing" }
      const waiting = (await marked.ids?.()) ?? []
      const sent = await pane.key(
        "Escape",
        {
          ready: async () => {
            if (!stillCurrent()) return false
            armRequested = true
            const armed = await mod.armStop({ turnId: turn, token, deadline, waiting }, remaining())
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
    if (outcome.outcome !== "stopped" && armRequested) {
      const committed = await mod.cancelStop(token, Math.max(1, answerBy - Date.now()))
      if (committed !== undefined) outcome = withdrawalOutcome(committed)
    }
    const waiting = marked.finish(outcome.outcome === "stopped" ? outcome.withdrawn : undefined)
    if (outcome.outcome === "stopped") {
      outcome = { outcome: "stopped", withdrawn: [...new Set([...outcome.withdrawn, ...waiting])] }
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

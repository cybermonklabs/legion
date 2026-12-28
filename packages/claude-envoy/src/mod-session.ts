import { randomUUID } from "node:crypto"
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  type AgentStreamToolApproval,
  readAgentStreamApprovals,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { rememberBounded } from "@legion/pi-shared/bounded-set"
import {
  type ComposerRecovery,
  type ComposerRecoveryResult,
  HOST_STOPPED,
  type ModCallArguments,
  type ModCallResults,
  type ModConfigRow,
  type ModContentBlock,
  type ModEffort,
  type ModEvent,
  type ModSessionState,
  type ModStatusMessage,
  type ModUnreadMessage,
  type ModWithdrawal,
  RECOVERY_MARKER_PREFIX,
} from "../hooks/mod-protocol"
import type { ClaudeToolApprovals } from "./claude-bridge-approvals"
import { claudeCommandOutput, claudeEchoedCommandLine } from "./claude-rows"
import type { ModLink } from "./mod-link"
import type { TmuxPaneInput } from "./session-title"

const COMPOSER_TIMEOUT_MS = 3_000

export class ComposerSendRefused extends Error {}

export type ModStopEvent =
  | { readonly kind: "state"; readonly state: ModSessionState | undefined }
  | Extract<ModEvent, { kind: "hello" | "turn-start" | "turn-complete" }>

export interface ModStopSession {
  connected(): boolean
  stopState(timeoutMs?: number): Promise<ModSessionState>
  pendingApproval?(turnId: string): string | null | undefined
  armStop(args: ModCallArguments["session.withdraw"], timeoutMs: number): Promise<boolean>
  cancelStop(token: string, timeoutMs: number): Promise<ModWithdrawal | undefined>
  watchStopEvents(report: (event: ModStopEvent) => void): () => void
}

const SHOW_TIMEOUT_MS = 30_000

const COMMAND_TIMEOUT_MS = 24 * 60 * 60 * 1_000

const FORK_TIMEOUT_MS = 10 * 60 * 1_000

const COMMAND_OUTPUT_MS = 2_000

const COMMAND_ECHO_MS = 1_000

const CLAIMED_ROWS_MAX = 64

const MODEL_CONFIG_KEY = "model"

export interface ModSession extends ModStopSession {
  readonly toolApprovals: ClaudeToolApprovals
  refreshStopState(): void
  observe(event: ModEvent): void
  runsCommandRow(row: string): boolean
  runsUnreadPrompt(row: string): boolean
  appendedRow(row: string): boolean
  show(card: {
    readonly text: string
    readonly content: readonly ModContentBlock[]
    readonly eventId?: string
    readonly dispatchMessageId?: string
  }): Promise<void>
  /** Hands the session a status line, which the mod appends as a row and starts no turn for. */
  showStatus(text: string): Promise<void>
  deliver(input: {
    readonly text: string
    readonly messageId: string
    readonly attempt?: number
    readonly content: readonly ModContentBlock[]
    readonly eventId?: string
    readonly failed?: (error: unknown) => void
    readonly recordRecovered?: (uuid: string) => Promise<void>
    readonly waits?: () => void
  }): Promise<string | undefined>
  runCommand(command: string, args: string, dispatchLine?: string): Promise<string>
  fork(prompt: string): Promise<string>
  setModel(model: string): Promise<ModCallResults["config.set"]>
  listConfig(timeoutMs: number): Promise<readonly ModConfigRow[]>
  setEffort(effort: ModEffort | null): Promise<ModEffort | null>
}

export interface ModSessionOptions {
  readonly link: Pick<ModLink, "request" | "connected">
  readonly pane?: TmuxPaneInput
  readonly warn: (text: string) => void
  readonly commandOutputMs?: number
  readonly commandEchoMs?: number
  readonly showMs?: number
}

interface CommandRun {
  token: string
  rows?: Promise<string>
  claiming: boolean
  echo?: string
  claimed?: () => void
  output?: string
  arrived?: () => void
  cancel?: () => void
}

function resultOutput(result: ModCallResults["command.run"]): string | undefined {
  if (result.text !== undefined && result.text.trim() !== "") return result.text
  const context = result.context?.join("\n\n")
  return context !== undefined && context.trim() !== "" ? context : undefined
}

export function modSession(options: ModSessionOptions): ModSession {
  const { link, warn } = options
  let nativeSession: string | undefined
  let managedPane = false
  let activeTurn: string | undefined
  let pending: Extract<AgentStreamToolApproval, { state: "pending" | "cancelled" | "unknown" }> | undefined
  let reportApproval: ((approval: AgentStreamToolApproval) => void) | undefined

  function endApproval(state: "cancelled" | "unknown"): void {
    if (!pending) return
    const request = pending
    pending = undefined
    reportApproval?.({ ...request, state })
  }

  const toolApprovals: ClaudeToolApprovals = {
    watch(report) {
      reportApproval = report
      return () => {
        if (reportApproval === report) {
          reportApproval = undefined
          pending = undefined
        }
      }
    },
    async decide(decision) {
      if (
        nativeSession === undefined ||
        decision.reason !== undefined ||
        activeTurn !== decision.turnId ||
        pending?.id !== decision.requestId ||
        pending.turnId !== decision.turnId
      ) return "refused"
      if (!link.connected()) return "unavailable"
      try {
        const result = await link.request(
          "tool.approval",
          { sessionId: nativeSession, decision },
          { timeoutMs: AGENT_STREAM_INTERRUPT_ANSWER_MS },
        )
        return result === "submitted" || result === "refused" ? result : "unavailable"
      } catch (error) {
        warn(`the Claude Code permission dialog did not answer — ${messageFor(error)}`)
        return "unavailable"
      }
    },
  }

  let turnRevision = 0
  let lastStopEvent: ModStopEvent | undefined
  const stopListeners = new Set<(event: ModStopEvent) => void>()
  const reportStopEvent = (event: ModStopEvent): void => {
    lastStopEvent = event
    turnRevision += 1
    for (const report of stopListeners) report(event)
  }
  const stopState = async (timeoutMs = 1_000): Promise<ModSessionState> => {
    const result = await link.request("session.state", undefined, { timeoutMs })
    if (typeof result?.interactive !== "boolean" || !Array.isArray(result.unread)) {
      throw new Error("the Claude Code mod did not report its current state")
    }
    return result
  }
  const recover = async (
    recovery: ComposerRecovery,
    beforeCommand?: (token: string) => void,
  ): Promise<ComposerRecoveryResult> => {
    const pane = options.pane
    if (pane === undefined) throw new Error("this session has no verified tmux pane")
    const revision = turnRevision
    await pane.verify()
    const token = randomUUID()
    const deadline = Date.now() + COMPOSER_TIMEOUT_MS
    const signal = AbortSignal.timeout(COMPOSER_TIMEOUT_MS)
    const remaining = (): number => Math.max(1, deadline - Date.now())
    const stillCurrent = (): boolean =>
      revision === turnRevision && !signal.aborted && Date.now() < deadline
    let sent = false
    let completed = false
    try {
      const prepared = await link.request(
        "composer.prepare",
        { token, deadline, recovery },
        { timeoutMs: remaining() },
      )
      if (prepared.deny !== undefined) throw new Error(prepared.deny)
      sent = await pane.key(
        "Enter",
        {
          ready: async () => {
            const result = await link.request(
              "composer.ready",
              { token },
              { timeoutMs: remaining() },
            )
            return result.ready && stillCurrent()
          },
          current: stillCurrent,
          beforeWrite: () => undefined,
        },
        signal,
      )
      if (!sent) throw new Error("the composer changed before the guarded Enter")
      const result = await link.request(
        "composer.finish",
        { token, sent },
        { timeoutMs: remaining() + (recovery.kind === "prompt" ? 300 : 0) },
      )
      if (result.kind !== "command") {
        completed = true
        return result
      }
      if (recovery.kind !== "command" || !stillCurrent()) {
        throw new Error("the guarded command admission expired")
      }
      beforeCommand?.(token)
      const output = await link.request(
        "composer.run",
        { token },
        { timeoutMs: COMMAND_TIMEOUT_MS },
      )
      completed = true
      return { kind: "command", output }
    } finally {
      if (!completed) {
        const cleanup = link
          .request("composer.finish", { token, sent: false }, { timeoutMs: 300 })
          .catch(() => undefined)
        if (recovery.kind === "prompt") await cleanup
      }
    }
  }
  const commandRuns: CommandRun[] = []
  const claimedEchoes = new Set<string>()
  const claimedUnreadPrompts = new Set<string>()
  const claimedAppends = new Set<string>()
  let behindEcho: CommandRun | undefined
  const outputMs = options.commandOutputMs ?? COMMAND_OUTPUT_MS
  const echoMs = options.commandEchoMs ?? COMMAND_ECHO_MS
  const showMs = options.showMs ?? SHOW_TIMEOUT_MS

  const runsCommandRow = (row: string): boolean => claimedEchoes.has(row)
  const runsUnreadPrompt = (row: string): boolean => claimedUnreadPrompts.has(row)
  const appendedRow = (row: string): boolean => claimedAppends.has(row)

  const commandRow = (uuid: string, content: readonly ModContentBlock[]): void => {
    if (claudeEchoedCommandLine(content) !== undefined) {
      const claiming = commandRuns.find((waiting) => waiting.claiming)
      behindEcho = claiming
      if (claiming === undefined) return
      claiming.claiming = false
      claiming.echo = uuid
      rememberBounded(claimedEchoes, uuid, CLAIMED_ROWS_MAX)
      claiming.claimed?.()
      return
    }
    const run = behindEcho
    behindEcho = undefined
    const output = claudeCommandOutput(content)
    if (output === undefined || run === undefined) return
    run.output = output
    run.arrived?.()
  }

  const endRun = (run: CommandRun): void => {
    run.claiming = false
    run.cancel?.()
    delete run.cancel
    delete run.claimed
    delete run.arrived
    if (behindEcho === run) behindEcho = undefined
    const at = commandRuns.indexOf(run)
    if (at !== -1) commandRuns.splice(at, 1)
  }

  const commandRowsOf = async (run: CommandRun): Promise<string> => {
    let cancelled = false
    let release: (() => void) | undefined
    run.cancel = () => {
      cancelled = true
      release?.()
    }
    try {
      const echoed = Promise.withResolvers<void>()
      const echoTimer = setTimeout(echoed.resolve, echoMs)
      echoTimer.unref()
      run.claimed = () => {
        clearTimeout(echoTimer)
        echoed.resolve()
      }
      release = run.claimed
      run.claiming = true
      await echoed.promise
      run.claiming = false
      if (cancelled || run.echo === undefined) return ""
      if (run.output === undefined) {
        const waited = Promise.withResolvers<void>()
        const timer = setTimeout(waited.resolve, outputMs)
        timer.unref()
        run.arrived = () => {
          clearTimeout(timer)
          waited.resolve()
        }
        release = run.arrived
        await waited.promise
      }
      return run.output ?? ""
    } finally {
      endRun(run)
    }
  }

  const written = async (
    message: ModUnreadMessage | ModStatusMessage,
    content: readonly ModContentBlock[],
    eventId: string | undefined,
  ): Promise<ModCallResults["session.message"]> =>
    await link.request(
      "session.message",
      { content, message, ...(eventId === undefined ? {} : { eventId }) },
      { timeoutMs: showMs },
    )

  return {
    connected: () => link.connected(),
    stopState,
    toolApprovals,
    pendingApproval(turnId) {
      if (pending?.turnId === turnId && activeTurn === turnId) return pending.id
      return managedPane ? null : undefined
    },
    async armStop(args, timeoutMs) {
      const result = await link.request("session.withdraw", args, { timeoutMs })
      return result.armed
    },
    async cancelStop(token, timeoutMs) {
      try {
        const { stop } = await link.request("session.withdraw-cancel", { token }, { timeoutMs })
        return stop?.token === token ? stop : undefined
      } catch (error) {
        warn(
          `a Stop's cancel of token ${token} got no answer from the mod, which may have withdrawn its messages — ${messageFor(error)}`,
        )
        return undefined
      }
    },
    watchStopEvents(report) {
      stopListeners.add(report)
      if (lastStopEvent !== undefined) report(lastStopEvent)
      return () => {
        stopListeners.delete(report)
      }
    },
    refreshStopState() {
      const revision = turnRevision
      void stopState().then(
        (state) => {
          if (revision === turnRevision) reportStopEvent({ kind: "state", state })
        },
        () => {
          if (revision === turnRevision) reportStopEvent({ kind: "state", state: undefined })
        },
      )
    },
    observe(event) {
      if (event.kind === "tool-approval") {
        if (event.sessionId !== nativeSession) return
        const approval = readAgentStreamApprovals([event.approval])?.[0]
        if (!approval) return
        if (approval.state === "pending") {
          if (approval.turnId !== activeTurn) return
          pending = approval
        } else if (pending?.id === approval.id) {
          pending = undefined
        }
        reportApproval?.(approval)
        return
      }
      if (event.kind === "hello" || event.kind === "session-id" || event.kind === "session-end") {
        if (event.kind === "hello") managedPane = event.managedPane === true
        endApproval("unknown")
        nativeSession = event.kind === "session-end" ? undefined : event.sessionId
        activeTurn = undefined
      } else if (event.kind === "turn-start") {
        if (activeTurn !== event.turnId) endApproval("unknown")
        activeTurn = event.turnId
      } else if (event.kind === "turn-complete" && activeTurn === event.turnId) {
        endApproval(event.stopReason === "aborted" ? "cancelled" : "unknown")
        activeTurn = undefined
      }
      if (event.kind === "hello" || event.kind === "turn-start" || event.kind === "turn-complete") {
        reportStopEvent(event)
      }
      if (event.kind === "command-complete") {
        const run = commandRuns.find((waiting) => waiting.token === event.token)
        if (run !== undefined) run.rows ??= commandRowsOf(run)
      }
      if (event.kind !== "append") return
      if (event.door === "command") commandRow(event.uuid, event.message.content)
      if (event.wrote === "message") rememberBounded(claimedAppends, event.uuid, CLAIMED_ROWS_MAX)
      if (event.wrote === "pointer") {
        rememberBounded(claimedUnreadPrompts, event.uuid, CLAIMED_ROWS_MAX)
      }
    },
    async show({ text, content, eventId, dispatchMessageId }) {
      const answer = await written(
        { kind: "card", text, ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }) },
        content,
        eventId,
      )
      if (answer.deny !== undefined) throw new Error(`the session refused the card: ${answer.deny}`)
    },
    async showStatus(text) {
      const answer = await written({ kind: "status", text }, [{ type: "text", text }], undefined)
      if (answer.deny !== undefined) {
        throw new Error(`the session refused the status line: ${answer.deny}`)
      }
    },
    async deliver({ text, messageId, attempt, content, eventId, failed, recordRecovered, waits }) {
      let answer: ModCallResults["session.message"]
      try {
        answer = await written(
          { kind: "person", messageId, ...(attempt === undefined ? {} : { attempt }), text },
          content,
          eventId,
        )
      } catch (error) {
        warn(`a message from Dispatch did not enter this session — ${messageFor(error)}`)
        throw error
      }
      if (answer.deny !== undefined) {
        let reason = answer.deny
        if (
          answer.as === "prompt" &&
          reason === HOST_STOPPED &&
          recordRecovered !== undefined &&
          !text.startsWith("/")
        ) {
          try {
            const result = await recover({
              kind: "prompt",
              marker: `${RECOVERY_MARKER_PREFIX}${randomUUID()}`,
              text,
              messageId,
              ...(eventId === undefined ? {} : { eventId }),
            })
            if (result.kind === "prompt") {
              await recordRecovered(result.uuid)
              return undefined
            }
            reason = result.kind === "refused" ? result.reason : "the guarded prompt wrote no row"
          } catch (error) {
            reason = messageFor(error)
          }
          throw new ComposerSendRefused(reason)
        }
        const refusal = new Error(`the session dropped the prompt: ${reason}`)
        if (answer.as !== "prompt" || failed === undefined) throw refusal
        warn(`a message from Dispatch did not enter this session — ${messageFor(refusal)}`)
        failed(refusal)
        return undefined
      }
      if (answer.as === "prompt" && answer.waits === true) waits?.()
      return answer.as === "row" ? answer.uuid : undefined
    },
    appendedRow,
    runsCommandRow,
    runsUnreadPrompt,
    async runCommand(command, args, dispatchLine) {
      const run: CommandRun = { claiming: false, token: randomUUID() }
      commandRuns.push(run)
      try {
        let result = await link.request(
          "command.run",
          { command, ...(args === "" ? {} : { args }), token: run.token },
          { timeoutMs: COMMAND_TIMEOUT_MS },
        )
        if (result.stopped === true) {
          if (dispatchLine === undefined || options.pane === undefined)
            throw new Error(HOST_STOPPED)
          const recovered = await recover(
            { kind: "command", text: dispatchLine, command, args },
            (token) => {
              run.token = token
            },
          )
          if (recovered.kind === "refused") throw new Error(recovered.reason)
          if (recovered.kind !== "command") {
            throw new Error("Claude Code did not run the guarded command")
          }
          result = recovered.output
        }
        run.rows ??= commandRowsOf(run)
        return resultOutput(result) ?? (await run.rows)
      } catch (error) {
        endRun(run)
        throw error
      }
    },
    async fork(prompt) {
      const result = await link.request("model.fork", { prompt }, { timeoutMs: FORK_TIMEOUT_MS })
      if (!result.isAnswered) throw new Error(result.reason)
      return result.text
    },
    async setModel(model) {
      return await link.request("config.set", { key: MODEL_CONFIG_KEY, value: model })
    },
    async listConfig(timeoutMs) {
      return await link.request("config.list", undefined, { timeoutMs })
    },
    async setEffort(effort) {
      const result = await link.request("set-effort", { effort })
      return result.effort
    },
  }
}

import type { DeliveryReplyArgs, DispatchDelivery } from "@legion/envoy-client/delivery"
import type { DispatchClient, DispatchClientOptions } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import type { PlacedWork } from "@legion/envoy-client/host/placed"
import type { BeginCommand } from "@legion/envoy-client/host/record-delivery"
import type { PersonEnd, PersonMessage } from "@legion/envoy-client/host/session-mail-host"
import type { ShellCommandOutcome } from "@legion/envoy-client/shell-host"
import type { ModContentBlock, ModEffort } from "../hooks/mod-protocol"
import { CLAUDE_EFFORT_LEVELS, CLAUDE_PROVIDER, listedModels } from "./agent-stream-claude"
import { AGENT_STREAM_CALL_TIMEOUT_MS } from "./agent-stream-runner"
import type { ClaudeRecordRuntime } from "./claude-record-delivery"
import type { ModHolder } from "./mod-holder"
import { ModRequestNotSentError, ModRequestUnansweredError } from "./mod-link"
import { ComposerSendRefused, type DeliveredMessage, type ModSession } from "./mod-session"
import { createRecordedUserTurns } from "./recorded-user-turns"

export const COMMAND_WAITING_MS = 10_000

export const COMMAND_WAITING_VARIABLE = "CLAUDE_ENVOY_COMMAND_WAITING_MS"

export function modelPicked(model: string): string {
  return `The session's model is now ${model}.`
}

export function modelNotSet(
  model: string,
  said: string,
  offered: readonly string[] | { readonly error: string },
): string {
  const why = said.trim().replace(/[.!?\u2026]+$/u, "")
  const models =
    "error" in offered
      ? `The models this session offers could not be read (${offered.error}).`
      : offered.length === 0
        ? "This session lists no model to pick."
        : `The models this session offers: ${offered.join(", ")}.`
  return `Claude Code did not set the model ${model} (${why === "" ? "it printed nothing" : why}). ${models}`
}

export function thinkingPicked(effort: ModEffort): string {
  return `The session's thinking level is now ${effort}.`
}

export interface UserTurnRouterOptions {
  readonly dispatch: (ms: number) => Promise<DispatchClient | undefined>
  readonly reply: (
    delivery: DispatchDelivery,
    result: DeliveryReplyArgs,
    acceptingSessionId?: string,
    client?: DispatchClientOptions,
  ) => Promise<void>
  readonly refreshSettings: () => void
  readonly warn: (text: string) => void
  readonly shellCommand?: (
    command: string,
    line: string,
    messageId: string,
    sessionId: string,
  ) => Promise<ShellCommandOutcome>
  readonly commandWaitingMs?: number
  readonly records: ClaudeRecordRuntime
  readonly lateRowMs?: number
}

export interface UserTurnMod<Effort> {
  readonly connected: () => boolean
  readonly deliver: (turn: {
    readonly text: string
    readonly messageId: string
    readonly attempt: number
    readonly content: readonly ModContentBlock[]
    readonly eventId?: string
    readonly mayWrite?: () => Promise<void>
    readonly saveAttempt?: () => Promise<void>
    readonly attribute?: (uuid: string) => Promise<void>
    readonly recordRecovered: (uuid: string) => Promise<void>
    readonly sessionId?: string
    readonly takenBy?: (holder: ModHolder) => void
  }) => Promise<DeliveredMessage>
  readonly turnRefused: (error: unknown) => error is Error
  readonly fork: (question: string) => Promise<string>
  readonly pickModel: (value: string) => Promise<string>
  readonly effort: (value: string) => Effort | undefined
  readonly setEffort: (effort: Effort) => Promise<Effort | null>
  readonly effortSet: (effort: Effort) => string
  readonly runCommand: (name: string, value: string, body: string) => Promise<string>
  readonly commandRefused: (name: string, output: string) => boolean
  readonly errorOutcome: (error: unknown) => DeliveryReplyArgs["command_outcome"]
}

export interface UserTurnRouter {
  carryOut(message: PersonMessage, begin: BeginCommand, work: PlacedWork<PersonEnd>): Promise<void>
}

function pickedEffort(value: string): ModEffort | undefined {
  const named = CLAUDE_EFFORT_LEVELS.find((level) => level === value)
  if (named !== undefined) return named
  const number = Number(value)
  return value !== "" && Number.isFinite(number) ? number : undefined
}

async function pickClaudeModel(session: ModSession, value: string): Promise<string> {
  const model = value.startsWith(`${CLAUDE_PROVIDER}/`)
    ? value.slice(CLAUDE_PROVIDER.length + 1)
    : value
  const set = await session.setModel(model)
  if (set.deny === undefined) return modelPicked(`${CLAUDE_PROVIDER}/${String(set.value)}`)
  const offered = await session
    .listConfig(AGENT_STREAM_CALL_TIMEOUT_MS)
    .then(listedModels)
    .catch((error: unknown) => ({ error: messageFor(error) }))
  throw new Error(modelNotSet(`${CLAUDE_PROVIDER}/${model}`, set.deny, offered))
}

export interface ClaudeUserTurnRouterOptions extends UserTurnRouterOptions {
  readonly session: ModSession
  readonly effortPicked: (effort: ModEffort) => void
}

function claudeUserTurnMod(options: ClaudeUserTurnRouterOptions): UserTurnMod<ModEffort> {
  const { session } = options
  return {
    connected: () => session.connected(),
    deliver: (turn) => session.deliver(turn),
    turnRefused: (error): error is ComposerSendRefused => error instanceof ComposerSendRefused,
    fork: (question) => session.fork(question),
    pickModel: (value) => pickClaudeModel(session, value),
    effort: pickedEffort,
    setEffort: (effort) => session.setEffort(effort),
    effortSet: (effort) => {
      options.effortPicked(effort)
      return thinkingPicked(effort)
    },
    runCommand: (name, value, body) => session.runCommand(name, value, body),
    commandRefused: (name, output) =>
      name === "effort" &&
      /^Invalid argument: [^\r\n]+\. Valid options are: [^\r\n]+$/.test(output),
    errorOutcome: (error) =>
      error instanceof ModRequestNotSentError
        ? "not_sent"
        : error instanceof ModRequestUnansweredError
          ? undefined
          : "refused",
  }
}

export function createUserTurnRouter(options: ClaudeUserTurnRouterOptions): UserTurnRouter {
  return createRecordedUserTurns(options, claudeUserTurnMod(options))
}

import { type Stats, unwatchFile, watchFile } from "node:fs"
import { rm } from "node:fs/promises"
import { homedir } from "node:os"
import { join } from "node:path"
import { setImmediate as nextTurn } from "node:timers/promises"
import {
  AGENT_STREAM_LIMITS,
  DELIVERY_CAPABILITIES,
  type DeliveryCapability,
  type LegacyAgentSubject,
  LISTENER_CALL_TIMEOUT_MS,
  legacyAgentSubject,
  MOVED_ACCEPTED_SEND_REPLY,
  normalizeSubscriptionTopic,
  ROLE_TOPIC_PREFIX,
  zodSchemaApi,
} from "@legion/contracts"
import { forgetBrokerSession } from "@legion/envoy-client/broker-credential"
import {
  type CloseRefusal,
  type ConsumerDelivery,
  type ConsumerDeliverySnapshot,
  type ConsumerFrame,
  type ConsumerGapNotice,
  createConsumerDelivery,
  gapNoticeText,
} from "@legion/envoy-client/consumer-delivery"
import {
  createDeliveryDedupe,
  type DeliveryClaim,
  type DeliveryReplyAnswer,
  type DeliveryReplyArgs,
  type DeliveryReplyTarget,
  type DispatchDelivery,
  inboundTimestamp,
  postDeliveryReply,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
} from "@legion/envoy-client/delivery"
import {
  closeReplayedRemoval,
  createDeliveryLedger,
  type DeliveryLedger,
  envoyNoticeText,
  type FailureNoticeEnvelope,
  failureNoticeFields,
  releasedOnResume,
} from "@legion/envoy-client/delivery-ledger"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import { DispatchClient, DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http"
import { sessionDirectory as dispatchSessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state"
import { REGISTRATION_SETTLE_MS, SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { LoggableError, messageFor, natsFailureReason } from "@legion/envoy-client/errors"
import {
  inboundRestoredNoticeText,
  inboundUnavailableNoticeText,
  UNREACHED_RETRY_TEXT,
} from "@legion/envoy-client/inbound-outage"
import type { RelayOutage } from "@legion/envoy-client/listener-relay"
import { lostAnswerNotice } from "@legion/envoy-client/lost-answer"
import { machineID } from "@legion/envoy-client/machine"
import {
  type RegistrationLane,
  type RegistrationSend,
  registrationLane,
  settledWithin,
} from "@legion/envoy-client/registration-lane"
import { refusedTopicsNoticeText, registerWithRelay } from "@legion/envoy-client/relay-registration"
import {
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionSettings,
} from "@legion/envoy-client/session-settings"
import { postSlackReply } from "@legion/envoy-client/slack-post"
import {
  namedShortRegistryRemovals,
  registrationTopics,
  registrySubscriptionTopics,
  rememberedTopics,
  replayFollowedSubjects,
  shortKeysForRetry,
  warningsForNamedTopics,
} from "@legion/envoy-client/stream-topics"
import {
  EnvoyToolOperation,
  envoyToolSpecs,
  keyTakenDetails,
  keyTakenText,
  publishConfirmationText,
  publishResultDetails,
  sendConfirmationText,
  sessionsOnMachine,
  type ToolArgumentsByOperation,
  type ToolSpec,
  toMessageMetadata,
} from "@legion/envoy-client/tool-contract"
import {
  createEnvoyClient,
  EnvoyApiError,
  type EnvoyClient,
  EnvoyUnreachedError,
  expandSubscriptionTopics,
  holderStateOf,
  isBusUnanswered,
  mayActOnRoleRecord,
  mergeInterestSources,
  newClientInstanceID,
  roleHeldBy,
  type SubscribeResult,
  withoutCredentialOncePerSession,
} from "@legion/envoy-client/transport"
import {
  actOnAttempt,
  frameOwnsHandoff,
  isUserTurnCandidate,
  STOP_ANSWER_WINDOW_MS,
  stopAnswerOwed,
  UserTurnUndecidedError,
} from "@legion/pi-shared/accept-user-turn"
import {
  handledAttemptKey,
  isTargetedPost,
  MOVED_BTW_REFUSAL,
  parseAttemptKey,
} from "@legion/pi-shared/dispatch-user-turn"
import { findPushedBranchHead, paneHandoffReport } from "@legion/pi-shared/handoff-record"
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { connect } from "nats"
import { z } from "zod"
import {
  type ModContentBlock,
  type ModEvent,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "../hooks/mod-protocol"
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
}
import { type AgentStreamRunner, startAgentStream } from "./agent-stream-runner"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import {
  admittingMoves,
  channelReopener,
  closeUnstartedConnection,
  dialChannelInbound,
  type ReopenConnection,
  type ReopenedConnection,
  START_STOPPING,
  sessionAdmission,
} from "./channel-connection"
import {
  type ChannelConnection,
  type ChannelTopicSubscription,
  type ChannelTopics,
  createChannelTopics,
  deliveryIdentity,
} from "./channel-topics"
import {
  claudeProjectDirectory,
  claudeSessionId,
  configuredValue,
  findClaudeTranscript,
  pluginDataDirectory,
} from "./claude-session"
import {
  bridgeSupportsStop,
  type ClaudeStop,
  type ClaudeStopHost,
  createClaudeStop,
  type StopQueueMark,
  type StopWithdrawal,
} from "./claude-stop"
import {
  claudeTranscriptRowSync,
  type NativeRowSync,
  readClaudeNativeSendTexts,
  readClaudeNativeUserRows,
} from "./claude-transcript"
import { inboundOffChannelSession, serveEnvoyOff } from "./envoy-off"
import { INBOUND_RESTORED_LINES, INBOUND_UNAVAILABLE_LINES } from "./inbound-outage-lines"
import { inboxAttemptUUID, inboxUserUUID } from "./inbox-uuid"
import { channelConnectionName, installedPluginVersion } from "./installed-build"
import {
  endPane,
  type LegionClaim,
  legionPane,
  logLegion,
  paneDaemonClient,
  startLegionClaim,
  stopPane,
} from "./legion-claim"
import {
  createInboxNotifier,
  INBOX_ATTEMPT_ROWS_VARIABLE,
  INBOX_CAPABILITIES,
  INBOX_RECEIPTS_VARIABLE,
  INBOX_STOP_VARIABLE,
  INBOX_VARIABLE,
  INBOX_WAITING_VARIABLE,
  InboxDropError,
  InboxGiveUpError,
  InboxLegacyConflictError,
  InboxUnansweredError,
  InboxUnrecordedSendError,
  trackPaneCards,
} from "./legion-inbox"
import {
  createPhaseHookEndpoint,
  PHASE_HOOK_TOOL_NAME,
  paneReminderLog,
  phaseHookToolDefinition,
  phaseStallFile,
} from "./legion-phase-hook"
import {
  answerLegionTool,
  LEGION_TOOL_NAME,
  type LegionToolRuntime,
  legionToolDefinition,
} from "./legion-tool"
import {
  type ModLink,
  ModRequestNotSentError,
  ModRequestUnansweredError,
  startModLink,
} from "./mod-link"
import { type ModSession, type ModStopSession, modSession } from "./mod-session"
import {
  type ReplayStateFile,
  type ReplayStateWriter,
  readReplayState,
  replayStateFile,
  replayStateWriter,
} from "./replay-state"
import { logRoleClaimWarnings } from "./role-claim-warnings"
import {
  pruneStaleSessionHandoffs,
  pruneStaleSessionRoles,
  readPersistedRole,
  readSessionHandoff,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  UnparseableRoleRecordError,
  writePersistedRole,
} from "./session-identity"
import {
  pruneStaleSessionTitles,
  readChosenTitleSync,
  sessionTitleFile,
  touchStateFile,
} from "./session-state"
import { type SessionTitle, sessionTitle, tmuxPaneInput } from "./session-title"
import { shorterInterval } from "./shorter-interval"
import { StartupDeferral } from "./startup-deferral"
import { gatedStderr } from "./stop-gates"
import { recordTakenMessage, type TakenMessage } from "./taken-messages"
import {
  bridgeWithdrewReply,
  type ClaudeUserTurnRouterOptions,
  COMMAND_WAITING_MS,
  COMMAND_WAITING_VARIABLE,
  type CommandRefusalReply,
  commandRecoveryAnswer,
  commandRecoveryTakes,
  createUserTurnRouter,
  nativeWritesUnread,
  type PreparedUserTurn,
  pendingWrites,
  replyWarning,
  STOP_WITHDREW_SEND,
  type TellSession,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "./user-turn-router"
import {
  HANDLED_ATTEMPTS_MAX,
  lateRowsUnread,
  pruneStaleSessionTurns,
  readUserTurnState,
  restoredNativeCandidates,
  restoredTakesPending,
  type UnreadNativeRows,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "./user-turn-state"
import { inboundUnavailableWithTopics } from "./withheld-topics-outage"

const CHANNEL_INSTRUCTIONS =
  "Use Envoy tools to message sessions, subscribe to events or manage role claims. " +
  "For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
  "Load the `using-dispatch` skill for the workflow."
const CHANNEL_INBOX_LIMIT = 50
const encoder = new TextEncoder()
const HANDOFF_POLL_MS = 250
const HANDOFF_FLUSH_TIMEOUT_MS = 10_000

async function withTimeout<T>(promise: Promise<T>, ms: number, what: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined
  const expired = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new LoggableError(`${what} timed out after ${ms} ms`)), ms)
  })
  try {
    return await Promise.race([promise, expired])
  } finally {
    clearTimeout(timer)
  }
}

function undefinedOnNotFound(error: unknown): undefined {
  if (error instanceof EnvoyApiError && error.details.status === 404) return undefined
  throw error
}

export const MCP_SERVER_INFO = { name: "envoy", version: packageVersion } as const

export const CLAUDE_ENVOY_USER_AGENT = `claude-envoy/${packageVersion}`

function legionPaneCapabilities(session: { readonly mod: boolean }): readonly DeliveryCapability[] {
  return session.mod ? [...INBOX_CAPABILITIES, "btw"] : INBOX_CAPABILITIES
}

export function sessionCapabilities(session: {
  readonly pane: boolean
  readonly mod: boolean
}): readonly DeliveryCapability[] {
  if (!session.pane) return session.mod ? DELIVERY_CAPABILITIES : []
  return legionPaneCapabilities(session)
}

interface ChannelNotificationOf<Take, Block> {
  readonly content: string
  readonly eventId?: string
  readonly nativeAttempt?: { readonly messageId: string; readonly attempt: number }
  readonly messageId?: string
  readonly publishedAt?: string
  readonly storedAt?: string
  readonly dispatchMessageId?: string
  readonly take?: Take
  readonly blocks?: readonly Block[]
  /** True for a notice that asks nothing of the model, which starts no turn in an idle session. */
  readonly status?: true
  readonly waitStart?: string
  readonly carried?: string
}

export type ChannelNotification = ChannelNotificationOf<TakenMessage, ModContentBlock>

export function terminalNotifier(claude: Pick<ModSession, "show" | "showStatus">): ChannelNotifier {
  return {
    notification: async ({ content, blocks, eventId, dispatchMessageId, status }) => {
      if (status === true) {
        await claude.showStatus(content)
        return "taken"
      }
      await claude.show({
        content: blocks ?? [{ type: "text", text: content }],
        text: content,
        ...(eventId === undefined ? {} : { eventId }),
        ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
      })
      return "taken"
    },
  }
}

export function claudeNotifier(
  claude: Pick<ModSession, "connected" | "show" | "showStatus">,
  pane?: ChannelNotifier,
): ChannelNotifier {
  return {
    ...(pane ?? terminalNotifier(claude)),
    note: (content) => (claude.connected() ? claude.showStatus(content) : undefined),
  }
}

export interface ChannelWithdrawal {
  readonly outcome: "withdrawn"
  readonly reason: string
}

export interface ChannelHold {
  readonly outcome: "held"
  readonly code: "undecided" | "take_unrecorded" | "frame_unrecorded"
  readonly decided: Promise<"taken">
}

async function untilTaken(outcome: ChannelNotificationOutcome | undefined): Promise<void> {
  if (typeof outcome === "object" && outcome.outcome === "held") await outcome.decided
}

export type ChannelNotificationOutcome = "taken" | ChannelWithdrawal | ChannelHold

interface ChannelNotifierOf<Notification> {
  notification(
    notification: Notification,
    relayDeliveryKey?: string,
  ): Promise<ChannelNotificationOutcome> | Promise<void>
  card?(notification: Notification): Promise<ChannelNotificationOutcome | undefined>
  note?(content: string): Promise<void> | undefined
  readonly queuesLines?: boolean
  announce?(frame: ChannelAnnouncement): () => void
}

export interface ChannelAnnouncement {
  readonly id?: string
  readonly nativeAttempt: { readonly messageId: string; readonly attempt: number }
  readonly waitStart: string
  readonly reason?: "undecided_input"
}

export type ChannelNotifier = ChannelNotifierOf<ChannelNotification>

export type RoleRegainReason = "reclaimed" | "reregistered"
export type RoleRegainHook = (role: string, reason: RoleRegainReason) => Promise<void>

export interface ChannelInboxEntry {
  readonly event_id: string
  readonly at: string
  readonly from: string
  readonly summary: string
}

type RelaySettlement = "done" | "nak"
type ReplyOnClose = () => Promise<RelaySettlement>
type ChannelDeliveryResult =
  | ChannelDeliveryOutcome
  | { readonly settlement: Promise<RelaySettlement | ChannelDeliveryOutcome> }
type PreparedChannelHandoffOf<Handoff> =
  | { readonly handoff: Handoff; readonly modRun?: true }
  | { readonly settle: ReplyOnClose }
type PreparedChannelHandoff = PreparedChannelHandoffOf<PreparedUserTurn["handoff"]>

interface UserTurnRouting {
  readonly router: UserTurnRouter
  readonly state: UserTurnState
}

interface ChannelDeliveryLifetime {
  readonly isOpen: () => boolean
  readonly started: () => void
  readonly replyOnClose: (reply: ReplyOnClose) => void
}

type ChannelReply = (
  target: DeliveryReplyTarget,
  result: DeliveryReplyArgs,
  recipient: string,
) => Promise<DeliveryReplyAnswer | undefined>

export interface ChannelDelivery {
  enqueue(
    input: ChannelDeliveryFrame,
    lifetime: ChannelDeliveryLifetime,
  ): Promise<ChannelDeliveryResult>
  inbox(): readonly ChannelInboxEntry[]
}

interface ChannelDeliveryFrame {
  readonly subject: string
  readonly raw: string
  readonly late?: boolean
  readonly frame?: ConsumerFrame
  readonly deliveryKey?: string | undefined
}

type ChannelDeliveryOutcome = boolean | "withdrawn" | "refused" | "passed over"

export interface ChannelDeliveryPath extends ChannelDelivery {
  markWaitingPersonMessages(turn?: string): StopQueueMark
  stopsSettled(): Promise<void>
  notice(content: string, addressed?: string): Promise<void>
  /** Shows a notice that asks nothing of the model and wakes no idle session. */
  status(content: string): Promise<void>
}

export interface FollowResult {
  readonly added: readonly string[]
  readonly warnings: readonly string[]
  readonly registrationError?: string
}

export interface UnfollowResult {
  readonly removed: readonly string[]
  readonly registrationError?: string
}

interface ChannelTurnStop {
  readonly capability:
    | { readonly stoppable: true; readonly path: "bridge" | "tmux" }
    | { readonly stoppable: false; readonly reason: string }
  stopTurn(
    turn: string,
  ): Promise<
    | {
        readonly outcome: "stopped"
        readonly withdrawn: readonly string[]
        readonly withdrawn_attempts?: readonly (number | null)[]
      }
    | { readonly outcome: "nothing" | "late" }
    | { readonly outcome: "cannot_stop"; readonly reason: string }
  >
  readonly watchTurns?: (
    report: (
      turn:
        | { readonly running: false }
        | { readonly running: true; readonly turn: string }
        | undefined,
    ) => void,
  ) => () => void
}

interface ChannelTurnStopParts<Host extends object, Mod> {
  readonly terminalMod: (context: {
    readonly options: { readonly claudeStop?: Host }
  }) => Mod | undefined
  readonly stopInput: (context: {
    readonly options: { readonly claudeStop?: Host }
    readonly terminalMod: Mod | undefined
  }) => Pick<
    ChannelDeliveryInputOf<unknown, unknown, unknown>,
    "bridgeQueue" | "unreadPersonMessages"
  >
  readonly start: (context: {
    readonly options: { readonly claudeStop?: Host }
    readonly identity: Pick<SessionIdentity, "id">
    readonly delivery: Pick<ChannelDeliveryPath, "markWaitingPersonMessages">
    readonly sessionStderr: (line: string) => void
  }) => {
    readonly turnStopLifetime: AbortController | undefined
    readonly turnStop: ChannelTurnStop | undefined
  }
}

interface ChannelSessionOf<Event> {
  readonly delivery: ChannelDelivery
  readonly turnStop?: ChannelTurnStop
  topics(): readonly string[]
  follow(topics: readonly string[]): Promise<FollowResult>
  unfollow(topics: readonly string[] | undefined): Promise<UnfollowResult>
  rememberRole(role: string): Promise<void>
  stopping(): boolean
  onRoleRegained(hook: RoleRegainHook): void
  capabilitiesChanged(): void
  observe(event: Event): void
  messageOf(row: string): string | undefined
  heldRow?(row: string): Promise<void> | undefined
  shutdown(retainRegistration?: () => Promise<boolean>): Promise<void>
}

export type ChannelSession = ChannelSessionOf<ModEvent>

interface ChannelSessionOptionsOf<Notification, Router, Title> {
  readonly identity: SessionIdentity
  readonly connection: ChannelConnection
  readonly notifier: ChannelNotifierOf<Notification>
  readonly capabilities: () => readonly DeliveryCapability[]
  readonly router?: Router
  readonly receiptBridge?: boolean
  readonly nativeUserRows?: (sessionId: string) => Promise<ReadonlySet<string>>
  readonly nativeRowSync?: (sessionId: string) => NativeRowSync
  readonly deliveryWritten?: (deliveryKey: string | undefined) => void
  readonly client: Pick<
    EnvoyClient,
    "subscribe" | "unsubscribe" | "unregisterSession" | "setRole" | "getRole" | "getInterest"
  >
  readonly heartbeatMs: number
  readonly configFile: SessionConfigFile
  readonly dispatch?: (ms: number) => Promise<DispatchClient | undefined>
  readonly handoffFlushTimeoutMs?: number
  readonly followSession?: () => Promise<void>
  readonly reportOutagesTo?: (outage: RelayOutage) => void
  readonly adopted?: (previous: string, next: string) => void
  readonly reopen?: ReopenConnection
  readonly startSignal?: AbortSignal
  readonly userAgent?: string
  readonly registrationSettleMs?: number
  readonly scheduleRetry?: (run: () => void, delayMs: number) => () => void
  readonly writePersistedRole?: typeof writePersistedRole
  readonly stateDirectory: string
  readonly clientInstanceID: string
  readonly handoffPid?: number
  readonly title?: Title
  readonly stampTitle?: (sessionId: string, title: string) => void
  readonly pluginVersion: string
  readonly pluginName: string
}

type DispatchSessionOptions = ChannelSessionOptionsOf<
  ChannelNotification,
  (
    state: UserTurnState,
    reply: UserTurnRouterOptions["reply"],
    taken: UserTurnRouterOptions["taken"],
    tell: TellSession,
    stopsSettled: NonNullable<UserTurnRouterOptions["stopsSettled"]>,
  ) => UserTurnRouter,
  SessionTitle
>

const argumentSchemas = new WeakMap<ToolSpec, z.ZodObject<z.ZodRawShape>>()
function argumentsSchema(spec: ToolSpec): z.ZodObject<z.ZodRawShape> {
  let schema = argumentSchemas.get(spec)
  if (schema === undefined) {
    schema = z.object(spec.arguments(zodSchemaApi(z)) as z.ZodRawShape)
    argumentSchemas.set(spec, schema)
  }
  return schema
}

function parseArguments<Operation extends EnvoyToolOperation>(
  spec: ToolSpec & { readonly operation: Operation },
  input: unknown,
): ToolArgumentsByOperation[Operation] {
  return argumentsSchema(spec).parse(input) as ToolArgumentsByOperation[Operation]
}

export function mcpResult(value: unknown): {
  readonly content: readonly { readonly type: "text"; readonly text: string }[]
} {
  return { content: [{ type: "text", text: JSON.stringify(value) }] }
}

function warnOnStderr(line: string): void {
  process.stderr.write(`envoy-channel: ${line}\n`)
}

function projectDirectory(): string {
  return claudeProjectDirectory(
    { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
    process.cwd(),
  )
}

export function channelToolDefinitions() {
  return envoyToolSpecs.map((spec) => ({
    name: spec.name,
    description: spec.description,
    inputSchema: z.toJSONSchema(argumentsSchema(spec)),
  }))
}

class UnsupportedEnvoyToolError extends Error {
  readonly name = "UnsupportedEnvoyToolError"

  constructor(readonly toolName: string) {
    super(`Unsupported Envoy tool: ${toolName}`)
  }
}

export async function postDispatchReply(
  identity: Pick<SessionIdentity, "id" | "directory">,
  configFile: SessionConfigFile,
  target: DeliveryReplyTarget,
  result: DeliveryReplyArgs,
  userAgent: string,
  acceptingSessionId?: string,
): Promise<DeliveryReplyAnswer> {
  const config = (
    await sessionDispatchSettings(configFile, process.env, {
      cwd: identity.directory,
      session: () => identity.id,
    })
  ).dispatch
  if (!config.enabled) throw new Error(config.error ?? config.notice)
  const replySessionId = identity.id
  if (result.command_outcome !== undefined && replySessionId !== acceptingSessionId) {
    const { command_outcome: _, ...ordinaryReply } = result
    return postDeliveryReply(config, replySessionId, target, ordinaryReply, userAgent)
  }
  return postDeliveryReply(config, replySessionId, target, result, userAgent)
}

export const DELIVERY_FAILED_LINE = "envoy-channel: a delivery failed — "

class ClosedRelayError extends Error {
  constructor() {
    super("the delivery's relay is closed")
  }
}

class TerminalAdmissionUnansweredError extends Error {
  override readonly name = "TerminalAdmissionUnansweredError"

  constructor(cause: Error) {
    super(cause.message, { cause })
  }
}

class PersonSendFailedError extends Error {
  override readonly name = "PersonSendFailedError"

  constructor(
    readonly delivery: DispatchDelivery,
    cause: unknown,
  ) {
    super(messageFor(cause), { cause })
  }
}

export async function userTurnDispatchClient(
  identity: SessionIdentity,
  configFile: SessionConfigFile,
  ms: number,
): Promise<DispatchClient | undefined> {
  const active = activeDispatchSettings(
    (
      await sessionDispatchSettings(configFile, process.env, {
        cwd: identity.directory,
        session: identity.id,
      })
    ).dispatch,
  )
  return active === null
    ? undefined
    : new DispatchClient(active.url, active.credential, fetch, {
        deadlineMs: ms,
        userAgent: CLAUDE_ENVOY_USER_AGENT,
      })
}

const STOP_ANSWER_DELIVERY_MARGIN_MS = 5_000

const STOP_ANSWER_SWITCH_MS = STOP_ANSWER_WINDOW_MS - STOP_ANSWER_DELIVERY_MARGIN_MS

export type StopAnswerSwitch = (passed: () => void) => () => void

const stopAnswerTimer: StopAnswerSwitch = (passed) => {
  const timer = setTimeout(passed, STOP_ANSWER_SWITCH_MS)
  timer.unref()
  return () => clearTimeout(timer)
}

interface WaitingPersonDelivery {
  readonly recipient: string
  readonly delivery: DispatchDelivery
  readonly key: string
  readonly state: UserTurnState
  readonly lifetime: ChannelDeliveryLifetime
  readonly result: PromiseWithResolvers<ChannelDeliveryResult>
  readonly recordWithdrawal: () => Promise<void>
  readonly canWithdraw: () => boolean
  admission?: Promise<"refused" | undefined>
  admitted: boolean
  marks?: Set<Promise<void>>
  withdrawn: boolean
}

interface StopRecord extends StopWithdrawal {
  readonly attempt: number
  readonly saved: Promise<void>
  readonly settle: (isNamed: boolean) => boolean
}

type StopAnswerEntry = { readonly record: StopRecord } | { readonly given: StopWithdrawal }

function deliveredDispatchMessage(rendered: RenderInboundResult): string | undefined {
  if (rendered.envelope?.source !== "dispatch" || !isTargetedPost(rendered.delivery)) {
    return undefined
  }
  return rendered.payloadShownAsText === undefined ? rendered.delivery.id : undefined
}

interface ChannelDeliveryInputOf<Notification, Routing, Take> {
  readonly identity: SessionIdentity
  readonly notifier: ChannelNotifierOf<Notification>
  readonly reply: ChannelReply
  readonly tell?: TellSession
  readonly routing?: () => Routing | undefined
  readonly deliveryWritten?: ((deliveryKey: string | undefined) => void) | undefined
  readonly taken?: (take: Take) => void
  readonly dispatch?: ((ms: number) => Promise<DispatchClient | undefined>) | undefined
  readonly bridgeQueue?: boolean
  readonly unreadPersonMessages?: () => Promise<readonly string[]>
  readonly stderr: (line: string) => void
  readonly stopping?: () => boolean
  readonly stopAnswerSwitch?: StopAnswerSwitch
}

type ChannelDeliveryInput = ChannelDeliveryInputOf<
  ChannelNotification,
  UserTurnRouting,
  TakenMessage
>

interface ChannelDeliveryState {
  tail: Promise<void>
}

function newChannelDeliveryState(): ChannelDeliveryState {
  return {
    tail: Promise.resolve(),
  }
}

interface DispatchCardContext {
  readonly input: Pick<ChannelDeliveryInput, "identity">
  readonly rendered: RenderInboundResult
}

function dispatchCardFields(
  context: DispatchCardContext,
): Pick<ChannelNotification, "dispatchMessageId" | "take"> {
  const { input, rendered } = context
  const delivered = deliveredDispatchMessage(rendered)
  return {
    ...(delivered === undefined ? {} : { dispatchMessageId: delivered }),
    ...(rendered.delivery !== undefined
      ? { take: { sessionId: input.identity.id, messageId: rendered.delivery.id } }
      : {}),
  }
}

function installDeliveryQueue(input: ChannelDeliveryInput) {
  const inbox: ChannelInboxEntry[] = []
  const vars = newChannelDeliveryState()

  let ended: Promise<void> = Promise.resolve()
  const waitingModRuns = new Set<object>()
  const notStarted = new Set<() => void>()

  const queued = <T>(
    work: (release: () => void, earlier: Promise<void>) => Promise<T>,
  ): Promise<T> => {
    const slot = Promise.withResolvers<void>()
    const release = input.notifier.queuesLines === true ? slot.resolve : () => undefined
    const earlier = ended
    const run = vars.tail.then(() => work(release, earlier))
    vars.tail = slot.promise
    ended = Promise.all([
      earlier,
      run.then(
        () => undefined,
        () => undefined,
      ),
    ]).then(() => undefined)
    void run.then(
      () => slot.resolve(),
      (error: unknown) => {
        slot.resolve()
        if (
          error instanceof ClosedRelayError ||
          error instanceof TerminalAdmissionUnansweredError
        ) {
          return
        }
        input.stderr(`${DELIVERY_FAILED_LINE}${messageFor(error)}\n`)
      },
    )
    return run
  }

  const list = (rendered: RenderInboundResult): void => {
    const envelope = rendered.envelope
    if (envelope === undefined) return
    const eventId = envelope.event_id
    if (eventId !== undefined && inbox.some((entry) => entry.event_id === eventId)) return
    if (rendered.payloadShownAsText !== undefined) {
      input.stderr(
        `envoy-channel: message ${eventId ?? "unknown"}'s payload is shown as its text; the card could not lay it out (${rendered.payloadShownAsText})\n`,
      )
    }
    inbox.unshift({
      event_id: eventId ?? "unknown",
      at: inboundTimestamp(envelope.issued_at),
      from: envelope.source_session ?? envelope.source,
      summary: envelope.payload_summary ?? "unknown",
    })
    if (inbox.length > CHANNEL_INBOX_LIMIT) inbox.pop()
  }

  const notification = (
    rendered: RenderInboundResult,
    content: string,
    frame: ConsumerFrame | undefined,
  ): ChannelNotification => {
    return {
      content,
      ...(isUserTurnCandidate(rendered)
        ? {
            nativeAttempt: {
              messageId: rendered.delivery.id,
              attempt: rendered.delivery.attempt,
            },
          }
        : {}),
      ...(rendered.envelope?.event_id === undefined ? {} : { eventId: rendered.envelope.event_id }),
      ...(frame === undefined ? {} : { storedAt: frame.storedAt }),
      ...dispatchCardFields({ input, rendered }),
    }
  }

  return {
    vars,
    inbox,
    queued,
    list,
    notification,
    waitingModRuns,
    notStarted,
  }
}

function installPersonQueue() {
  const waiting = new Set<WaitingPersonDelivery>()
  const reservations = new Set<WaitingPersonDelivery>()
  const stopHolds = new Set<Promise<void>>()
  const stopsInFlight = new Set<Promise<void>>()
  const namedByStops = new Map<string, UserTurnState>()
  const recordedByStops = new Map<string, UserTurnState>()
  const modHandoffs = new Map<string, string>()
  const movedReplies = new Set<string>()
  const framedAttempt = new Map<string, string>()
  const releaseSlot = (entry: WaitingPersonDelivery): void => {
    reservations.delete(entry)
  }

  const whileQueued = async <T>(
    entry: WaitingPersonDelivery,
    work: () => Promise<T>,
  ): Promise<T | "withdrawn"> => {
    while (!entry.withdrawn && ((entry.marks?.size ?? 0) > 0 || stopHolds.size > 0)) {
      await Promise.race([...(entry.marks ?? []), ...stopHolds])
    }
    return entry.withdrawn ? "withdrawn" : work()
  }

  const turns = { preparing: Promise.resolve() }

  return {
    waiting,
    reservations,
    stopHolds,
    stopsInFlight,
    namedByStops,
    recordedByStops,
    modHandoffs,
    movedReplies,
    framedAttempt,
    releaseSlot,
    whileQueued,
    turns,
  }
}

type PersonQueuePart = ReturnType<typeof installPersonQueue>

function installPersonReplies(input: ChannelDeliveryInput, scope: PersonQueuePart) {
  const { waiting, reservations, stopHolds, stopsInFlight, namedByStops, recordedByStops, releaseSlot } = scope
  let readingUnread:
    | { readonly recipient: string; readonly promise: Promise<readonly string[]> }
    | undefined
  const passOverLateBtw = (rendered: RenderInboundResult): boolean => {
    if (rendered.delivery?.mode !== "btw") return false
    input.stderr(
      `envoy-channel: passing over late BTW ${rendered.envelope?.event_id ?? "unknown"}: it was asked while this session was not taking messages\n`,
    )
    return true
  }

  const refuse = async (
    delivery: DeliveryReplyTarget,
    recipient: string,
    refusal: string,
    reason: string,
  ): Promise<"refused"> => {
    try {
      await input.reply(delivery, { error: reason }, recipient)
    } catch (error) {
      if (!(error instanceof DispatchWriteLandedError)) {
        throw new Error(
          `Could not report the ${refusal} for ${delivery.id}: ${messageFor(error)}`,
          { cause: error },
        )
      }
      input.stderr(
        `envoy-channel: the ${refusal} landed on Dispatch, which gave no copy of its answer — ${error.message}\n`,
      )
    }
    return "refused"
  }

  const savedAttempt = (routing: UserTurnRouting | undefined, key: string): boolean => {
    if (routing === undefined) return false
    const { router, state } = routing
    return (
      state.withdrawal(key) !== undefined ||
      state.nativeWritten(key) ||
      state.receiptConfirmed(key) ||
      state.command(key) !== undefined ||
      state.canRecover(key) ||
      state.handled(key) ||
      router.holdsAttempt(key)
    )
  }

  const refuseFull = (
    delivery: DispatchDelivery,
    recipient: string,
    routing: UserTurnRouting,
  ): Promise<"refused" | undefined> => {
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    return actOnAttempt(key, () =>
      savedAttempt(routing, key)
        ? undefined
        : refuse(
            delivery,
            recipient,
            "queue-full refusal",
            `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`,
          ),
    )
  }

  const bridgeWithdrew = async (
    delivery: DispatchDelivery,
    recipient: string,
    reason: string,
  ): Promise<"withdrawn" | "refused"> => {
    if (stopsInFlight.size > 0) await Promise.all(stopsInFlight)
    const key = handledAttemptKey(delivery.id, delivery.attempt)
    const outcome = await actOnAttempt(
      key,
      async (): Promise<"withdrawn" | "refused" | UserTurnRouter> => {
        const routing = input.routing?.()
        const state = routing?.state
        if (namedByStops.has(key) || state?.receiptConfirmed(key)) return "withdrawn"
        if (routing?.state.withdrawalRestored(key)) {
          const owed = stopAnswerOwed(routing.state.stopAnswerDue(key), routing.state.now())
          return owed ? routing.router : "withdrawn"
        }
        if (recordedByStops.has(key)) {
          await refuse(delivery, recipient, "Stop's withdrawal", STOP_WITHDREW_SEND)
        } else {
          await refuse(delivery, recipient, "bridge's withdrawal", bridgeWithdrewReply(reason))
        }
        await state?.confirmRefusal(key)
        return "refused"
      },
    )
    if (typeof outcome === "string") return outcome
    void outcome.recover()
    return "withdrawn"
  }

  const admitTerminal = async (
    entry: WaitingPersonDelivery,
    delivery: DispatchDelivery,
    unread: () => Promise<readonly string[]>,
    routing: UserTurnRouting,
    preceding: Promise<void>,
  ): Promise<"refused" | undefined> => {
    if (stopHolds.size > 0) await Promise.all(stopHolds)
    if (!entry.lifetime.isOpen()) return undefined
    const held = new Set<string>()
    for (const other of reservations) {
      if (
        other.recipient === entry.recipient &&
        other.lifetime.isOpen() &&
        other.admitted &&
        !waiting.has(other)
      ) {
        held.add(other.delivery.id)
      }
    }
    if (readingUnread?.recipient !== entry.recipient) {
      const promise = unread().finally(() => {
        if (readingUnread?.promise === promise) readingUnread = undefined
      })
      readingUnread = { recipient: entry.recipient, promise }
    }
    let unreadIds: readonly string[]
    try {
      unreadIds = await readingUnread.promise
    } catch (error) {
      if (error instanceof ModRequestNotSentError || error instanceof ModRequestUnansweredError) {
        throw new TerminalAdmissionUnansweredError(error)
      }
      throw error
    }
    for (const id of unreadIds) held.add(id)
    if (!entry.lifetime.isOpen()) return undefined
    for (const other of reservations) {
      if (other.recipient === entry.recipient && other.lifetime.isOpen() && other.admitted) {
        held.add(other.delivery.id)
      }
    }
    if (held.size >= WITHDRAWABLE_MESSAGE_LIMIT && !held.has(entry.delivery.id)) {
      await preceding
      const outcome = await refuseFull(delivery, entry.recipient, routing)
      if (outcome !== undefined) {
        waiting.delete(entry)
        releaseSlot(entry)
        entry.lifetime.started()
        return outcome
      }
    }
    entry.admitted = true
    return undefined
  }

  const movedReply = async (
    target: DispatchDelivery,
    result: DeliveryReplyArgs,
    recipient: string,
  ): Promise<boolean> => {
    try {
      await input.reply(target, result, recipient)
      return true
    } catch (error) {
      input.stderr(`envoy-channel: ${replyWarning(target.id, error)}\n`)
      if (!(error instanceof DispatchWriteLandedError)) return false
      const notice = lostAnswerNotice(target, result, error)
      if (notice !== undefined) input.tell?.(notice, recipient)
      return true
    }
  }

  const settleReturnedCommand = async (
    state: UserTurnState,
    key: string,
    target: DispatchDelivery,
    recipient: string,
    refusal: CommandRefusalReply | undefined,
  ): Promise<RelaySettlement> => {
    try {
      const posted = await actOnAttempt(key, () =>
        state.settleCommand(key, async () => {
          const answer = commandRecoveryAnswer(state.command(key), refusal)
          const answered = await movedReply(target, answer, recipient)
          if (answered && commandRecoveryTakes(answer)) {
            input.taken?.({ sessionId: recipient, messageId: target.id })
          }
          return answered
        }),
      )
      return posted ? "done" : "nak"
    } catch (error) {
      input.stderr(
        `envoy-channel: could not record the refusal of slash command ${target.id} — ${messageFor(error)}\n`,
      )
      return "nak"
    }
  }

  const answeredAs = (state: UserTurnState, key: string): "held" | "tag" =>
    !state.writeUnknown(key) || state.leftUnknownByStop(key) ? "held" : "tag"

  const recordStopWithdrawal = (state: UserTurnState, key: string): Promise<void> =>
    state.withdraw(key, state.withdrawal(key) ?? "")

  const settleStopWithdrawal =
    (state: UserTurnState, key: string): StopRecord["settle"] =>
    (isNamed) => {
      if (isNamed) namedByStops.set(key, state)
      else state.withdrawalUnnamed(key)
      return !isNamed
    }

  return {
    passOverLateBtw,
    refuseFull,
    bridgeWithdrew,
    admitTerminal,
    movedReply,
    settleReturnedCommand,
    savedAttempt,
    recordStopWithdrawal,
    settleStopWithdrawal,
    answeredAs,
    refuse,
  }
}

type PersonRepliesPart = ReturnType<typeof installPersonReplies>

interface MalformedDeliveryContext {
  readonly input: Pick<ChannelDeliveryInput, "reply" | "stderr" | "routing">
  readonly savedAttempt: PersonRepliesPart["savedAttempt"]
  readonly vars: Readonly<ChannelDeliveryState>
  readonly rendered: RenderInboundResult
  readonly lifetime: ChannelDeliveryLifetime
  readonly recipient: string
}

function refuseMalformedDelivery(context: MalformedDeliveryContext): Promise<boolean> | undefined {
  const { input, vars, rendered, lifetime, recipient, savedAttempt } = context
  if (rendered.rejectedDelivery !== undefined) {
    const rejected = rendered.rejectedDelivery
    input.stderr(`envoy-channel: rejecting malformed Dispatch targeted delivery ${rejected.id}\n`)
    lifetime.started()
    const routing = input.routing?.()
    const key = handledAttemptKey(rejected.id, rejected.attempt)
    return actOnAttempt(key, async () => {
      if (!savedAttempt(routing, key)) {
        await input.reply(rejected, { error: "Invalid Dispatch targeted delivery frame" }, recipient)
      }
    }).then(
        () => false,
        (error: unknown) => {
          input.stderr(
            error instanceof DispatchWriteLandedError
              ? `envoy-channel: the report of the rejected delivery landed on Dispatch, which gave no copy of its answer — ${error.message}\n`
              : `envoy-channel: could not report the rejected delivery to Dispatch — ${messageFor(error)}\n`,
          )
          return false
        },
      )
  }
  if (rendered.malformedDelivery === true) {
    input.stderr(
      "envoy-channel: dropping malformed Dispatch targeted delivery without a reply address\n",
    )
    return vars.tail.then(() => false)
  }
  return undefined
}

type PersonDeliveryContext = PersonQueuePart & PersonRepliesPart & {
  readonly input: Pick<ChannelDeliveryInput, "routing" | "bridgeQueue" | "unreadPersonMessages">
  readonly rendered: RenderInboundResult
  readonly lifetime: ChannelDeliveryLifetime
  readonly recipient: string
  readonly frame: ConsumerFrame | undefined
  readonly checkRecipient: () => void
  readonly frameDone: Promise<unknown>
  readonly waitStart: string
  readonly started: () => void
}

function startPersonDelivery(context: PersonDeliveryContext) {
  const { input, rendered, lifetime, recipient, frame, checkRecipient, frameDone, waitStart,
    started, turns, framedAttempt, reservations, waiting, releaseSlot, recordStopWithdrawal,
    whileQueued, refuseFull, admitTerminal, movedReply, settleReturnedCommand, modHandoffs,
    movedReplies } = context
  const routing = rendered.delivery === undefined ? undefined : input.routing?.()
  if (rendered.delivery !== undefined) {
    const { id, attempt } = rendered.delivery
    const framedKey = handledAttemptKey(id, attempt)
    const framed = framedAttempt.get(id)
    if (framed === undefined) {
      rememberBoundedEntry(framedAttempt, id, framedKey, HANDLED_ATTEMPTS_MAX)
    } else if (framed !== framedKey) framedAttempt.set(id, "")
  }
  const candidate =
    input.bridgeQueue === true || input.unreadPersonMessages !== undefined
      ? routing?.router.withdrawalCandidate?.(rendered)
      : undefined
  let entry: WaitingPersonDelivery | undefined
  if (candidate !== undefined && routing !== undefined) {
    let reserved = 0
    for (const other of reservations) {
      if (other.recipient === recipient && other.lifetime.isOpen()) reserved += 1
    }
    const full = reserved >= WITHDRAWABLE_MESSAGE_LIMIT
    const key = handledAttemptKey(candidate.id, candidate.attempt)
    const { state } = routing
    entry = {
      recipient,
      delivery: candidate,
      key,
      state,
      lifetime,
      result: Promise.withResolvers<ChannelDeliveryResult>(),
      canWithdraw: () => routing.router.canWithdraw(key),
      recordWithdrawal: () => recordStopWithdrawal(state, key),
      admitted: !full && input.unreadPersonMessages === undefined,
      withdrawn: false,
    }
    waiting.add(entry)
    reservations.add(entry)
    const reservedEntry = entry
    if (full) {
      reservedEntry.admission = turns.preparing
        .then(() => refuseFull(candidate, recipient, routing))
        .then((outcome) => {
          if (outcome === undefined) reservedEntry.admitted = true
          else {
            waiting.delete(reservedEntry)
            releaseSlot(reservedEntry)
            lifetime.started()
          }
          return outcome
        })
    } else if (input.unreadPersonMessages !== undefined) {
      reservedEntry.admission = admitTerminal(
        reservedEntry,
        candidate,
        input.unreadPersonMessages,
        routing,
        turns.preparing,
      )
    }
    void reservedEntry.admission?.then(
      (outcome) => {
        if (outcome !== undefined) reservedEntry.result.resolve(outcome)
      },
      (error: unknown) => {
        waiting.delete(reservedEntry)
        releaseSlot(reservedEntry)
        if (!reservedEntry.withdrawn) reservedEntry.result.reject(error)
      },
    )
  }
  const startHandoff = (): void => {
    checkRecipient()
    if (entry !== undefined) waiting.delete(entry)
    lifetime.started()
    started()
  }
  const guardWrite = <T>(write: () => Promise<T>): Promise<T | "withdrawn"> =>
    entry === undefined ? write() : whileQueued(entry, write)
  const btw =
    routing !== undefined && rendered.delivery?.mode === "btw" ? rendered.delivery : undefined
  if (btw !== undefined) {
    lifetime.replyOnClose(async () =>
      (await movedReply(btw, { error: MOVED_BTW_REFUSAL }, recipient)) ? "done" : "nak",
    )
  }
  const prepared: Promise<PreparedChannelHandoff | undefined> | undefined =
    routing === undefined
      ? undefined
      : turns.preparing.then<PreparedChannelHandoff | undefined>(async () => {
          checkRecipient()
          if (entry?.admission !== undefined) {
            const outcome = await entry.admission
            if (outcome !== undefined) return undefined
          }
          if (entry?.withdrawn) return undefined
          if (!isUserTurnCandidate(rendered)) {
            const btw = await routing.router.prepare(rendered, checkRecipient, startHandoff, {
              frame,
              handoffEnds: frameDone,
            })
            return btw === undefined ? undefined : { ...btw, modRun: true as const }
          }
          const target = rendered.delivery
          const { state } = routing
          const key = handledAttemptKey(target.id, target.attempt)
          if (state.command(key) !== undefined && state.withdrawal(key) === undefined) {
            if (entry !== undefined) {
              waiting.delete(entry)
              releaseSlot(entry)
            }
            let settlement: Promise<RelaySettlement> | undefined
            const settle = (): Promise<RelaySettlement> =>
              (settlement ??= settleReturnedCommand(
                state,
                key,
                target,
                recipient,
                routing.router.commandRefusal,
              ))
            lifetime.replyOnClose(settle)
            return { settle }
          }
          const handOver = (): void => {
            startHandoff()
            if (
              input.unreadPersonMessages !== undefined &&
              candidate !== undefined &&
              state.withdrawal(key) === undefined
            ) {
              rememberBoundedEntry(modHandoffs, key, recipient, HANDLED_ATTEMPTS_MAX)
            }
          }
          const turn = routing.router.prepare(rendered, checkRecipient, handOver, {
            frame,
            guardWrite,
            handoffEnds: frameDone,
            waitStart,
          })
          const recorded = turn.then(async (write) => {
            if (write === undefined && entry !== undefined) {
              waiting.delete(entry)
              releaseSlot(entry)
            }
            if (write?.acceptedKind !== "command") return write
            await state.queueCommand(key)
            return {
              modRun: true as const,
              handoff: async () => {
                await guardWrite(() =>
                  actOnAttempt(key, () =>
                    state.startCommand(
                      key,
                      () => {
                        checkRecipient()
                        return entry?.withdrawn !== true
                      },
                      () => {
                        startHandoff()
                        write.handoff()
                      },
                    ),
                  ),
                )
                return entry?.withdrawn ? ("withdrawn" as const) : undefined
              },
            }
          })
          lifetime.replyOnClose(async () => {
            if (entry?.withdrawn) return "done"
            const write = await turn
            if (entry?.withdrawn) return "done"
            if (write?.acceptedKind === "command") {
              return settleReturnedCommand(
                state,
                key,
                target,
                recipient,
                routing.router.commandRefusal,
              )
            }
            if (write?.acceptedKind === "plain" && !write.unconfirmedWrite) {
              await actOnAttempt(key, async () => {
                if (state.withdrawal(key) !== undefined) return
                rememberBounded(movedReplies, key, HANDLED_ATTEMPTS_MAX)
                await movedReply(target, { body: MOVED_ACCEPTED_SEND_REPLY }, recipient)
              })
            }
            return "nak"
          })
          return recorded
        })
  if (prepared !== undefined) {
    turns.preparing = prepared.then(
      () => undefined,
      () => undefined,
    )
  }
  return { routing, entry, prepared, startHandoff, guardWrite }
}

interface PersonTurnStepContext {
  readonly entry: WaitingPersonDelivery | undefined
  readonly write: PreparedChannelHandoff | undefined
  readonly refusal: "refused" | undefined
}

type PersonTurnStep =
  | { readonly early: ChannelDeliveryResult }
  | {
      readonly write: Exclude<PreparedChannelHandoff, { readonly settle: ReplyOnClose }> | undefined
    }

function personTurnStep(context: PersonTurnStepContext): PersonTurnStep {
  const { entry, write, refusal } = context
  if (refusal !== undefined) return { early: refusal }
  if (entry?.withdrawn) return { early: "withdrawn" }
  if (write !== undefined && "settle" in write) return { early: { settlement: write.settle() } }
  return { write }
}

interface WholeBodyContext {
  readonly input: Pick<ChannelDeliveryInput, "dispatch">
  readonly rendered: RenderInboundResult
  readonly raw: string
  readonly subject: string
  readonly recipient: string
}

async function readWholeBody(context: WholeBodyContext): Promise<RenderInboundResult> {
  const { input, rendered, raw, subject, recipient } = context
  return input.dispatch === undefined
    ? rendered
    : renderWithWholeBody(rendered, recipient, input.dispatch, (whole) =>
        renderInbound(raw, recipient, subject, whole),
      )
}

interface LegionWithdrawalContext {
  readonly rendered: RenderInboundResult
  readonly write: PreparedChannelHandoffOf<unknown> | undefined
  readonly outcome: ChannelWithdrawal
}

function withdrawnPersonMessage(context: LegionWithdrawalContext): DispatchDelivery {
  const { rendered, write, outcome } = context
  if (write === undefined || rendered.delivery === undefined) {
    throw new Error(
      `the Legion inbox withdrew ${rendered.envelope?.event_id ?? "a line"}, which carries no person's message: ${outcome.reason}`,
    )
  }
  return rendered.delivery
}

interface ShownTakeContext {
  readonly input: Pick<ChannelDeliveryInput, "taken">
  readonly rendered: RenderInboundResult
  readonly recipient: string
  readonly write: PreparedChannelHandoff | undefined
  readonly outcome: Exclude<
    Awaited<ReturnType<PreparedUserTurn["handoff"]>>,
    ChannelWithdrawal | "withdrawn" | "refused"
  >
}

function recordShownTake(context: ShownTakeContext): void {
  const { input, rendered, recipient, write, outcome } = context
  if (write === undefined && outcome === "taken" && rendered.delivery !== undefined) {
    input.taken?.({ sessionId: recipient, messageId: rendered.delivery.id })
  }
}

type ReservedDeliveryContext = Pick<PersonQueuePart, "waiting" | "releaseSlot"> & {
  readonly entry: WaitingPersonDelivery | undefined
  readonly run: Promise<ChannelDeliveryResult>
}

function reservedDeliveryResult(context: ReservedDeliveryContext): Promise<ChannelDeliveryResult> {
  const { waiting, releaseSlot, entry, run } = context
  if (entry === undefined) return run
  const reservedEntry = entry
  void run.then(
    (outcome) => {
      waiting.delete(reservedEntry)
      releaseSlot(reservedEntry)
      if (!reservedEntry.withdrawn) reservedEntry.result.resolve(outcome)
    },
    (error: unknown) => {
      waiting.delete(reservedEntry)
      releaseSlot(reservedEntry)
      if (!reservedEntry.withdrawn) reservedEntry.result.reject(error)
    },
  )
  return reservedEntry.result.promise
}

type WaitingMarkContext = PersonQueuePart & PersonRepliesPart & {
  readonly input: Pick<ChannelDeliveryInput, "identity" | "unreadPersonMessages" | "routing" | "stopAnswerSwitch" | "stderr" | "stopping">
}

function markWaitingMessages(context: WaitingMarkContext, turn?: string): StopQueueMark {
  const { input, waiting, stopHolds, stopsInFlight, namedByStops, recordedByStops,
    modHandoffs, framedAttempt, releaseSlot, movedReplies, recordStopWithdrawal,
    settleStopWithdrawal, answeredAs, refuse } = context
  const armStopSwitch = input.stopAnswerSwitch ?? stopAnswerTimer
  const captured: WaitingPersonDelivery[] = []
  const hold = Promise.withResolvers<void>()
  const answered = Promise.withResolvers<void>()
  const leaveStopsInFlight = (): void => {
    stopsInFlight.delete(answered.promise)
    answered.resolve()
  }
  let pastSwitch = false
  for (const entry of waiting) {
    if (entry.recipient !== input.identity.id || !entry.lifetime.isOpen()) continue
    entry.marks ??= new Set()
    entry.marks.add(hold.promise)
    captured.push(entry)
  }
  const routing = input.routing?.()
  const restored =
    routing === undefined
      ? []
      : routing.state.receiptAttempts().flatMap((key) => {
          const attempt = parseAttemptKey(key)
          return attempt === undefined ||
            captured.some(
              (entry) => handledAttemptKey(entry.delivery.id, entry.delivery.attempt) === key,
            ) ||
            routing.state.withdrawal(key) !== undefined ||
            !routing.router.canWithdraw(key)
            ? []
            : [{ key, id: attempt.messageId, attempt: attempt.attempt }]
        })
  const reservedAtSnapshot = new Set(routing?.state.receiptAttempts())
  const armedKeys = new Set<string>()
  if (input.unreadPersonMessages !== undefined) stopHolds.add(hold.promise)
  stopsInFlight.add(answered.promise)
  const disarmSwitch = armStopSwitch(() => {
    pastSwitch = true
    leaveStopsInFlight()
  })
  return {
    async ids() {
      await Promise.allSettled(captured.map((entry) => entry.admission))
      const attempts = [
        ...captured
          .filter(
            (entry) =>
              entry.admitted &&
              !entry.withdrawn &&
              entry.lifetime.isOpen() &&
              entry.canWithdraw(),
          )
          .map(({ delivery: { id, attempt } }) => ({ id, attempt })),
        ...restored
          .filter(({ key }) => routing?.router.canWithdraw(key) === true)
          .map(({ id, attempt }) => ({ id, attempt })),
      ]
      for (const { id, attempt } of attempts) armedKeys.add(handledAttemptKey(id, attempt))
      return attempts
    },
    modWithdrawal(id) {
      const attempts = new Set<number>()
      const consider = (key: string): void => {
        if (armedKeys.has(key)) return
        const parsed = parseAttemptKey(key)
        if (parsed?.messageId === id) attempts.add(parsed.attempt)
      }
      for (const [key, recipient] of modHandoffs) {
        if (recipient === input.identity.id) consider(key)
      }
      for (const entry of reservations) {
        if (entry.recipient === input.identity.id) consider(entry.key)
      }
      for (const key of routing?.state.receiptAttempts() ?? []) consider(key)
      const attempt = attempts.size === 1 ? attempts.values().next().value : undefined
      if (attempt === undefined) {
        input.stderr(
          `envoy-channel: cannot identify one attempt for mod-withdrawn message ${id}; Stop uses Dispatch's newest-attempt rule\n`,
        )
      }
      return attempt === undefined ? { id } : { id, attempt }
    },
    async finish(stopped, named = []) {
      const fromHost: StopAnswerEntry[] = []
      const fromBridge: StopRecord[] = []
      const fromQueue: StopRecord[] = []
      const fromRestored: StopRecord[] = []
      const leftUnknown: Promise<void>[] = []
      try {
        for (const entry of captured) {
          if (
            !entry.marks?.delete(hold.promise) ||
            stopped === undefined ||
            !entry.admitted ||
            entry.withdrawn ||
            !waiting.has(entry) ||
            !entry.lifetime.isOpen() ||
            !entry.canWithdraw()
          ) {
            continue
          }
          entry.withdrawn = true
          waiting.delete(entry)
          releaseSlot(entry)
          entry.lifetime.started()
          const { delivery, recipient, key, state } = entry
          fromQueue.push({
            id: delivery.id,
            attempt: delivery.attempt,
            saved: entry.recordWithdrawal(),
            settle: (isNamed) => {
              if (isNamed) {
                entry.result.resolve("withdrawn")
                return false
              }
              state.withdrawalUnnamed(key)
              entry.result.resolve(
                actOnAttempt(key, async (): Promise<ChannelDeliveryResult> => {
                  if (state.receiptConfirmed(key)) return "withdrawn"
                  const refused = await refuse(
                    delivery,
                    recipient,
                    "Stop's withdrawal",
                    STOP_WITHDREW_SEND,
                  )
                  await state.confirmReceipt(key)
                  return refused
                }),
              )
              return false
            },
          })
        }
        if (stopped !== undefined && routing !== undefined) {
          const { state } = routing
          for (const { key, id, attempt } of restored) {
            if (
              !routing.router.canWithdraw(key, {
                restored: { movedReply: movedReplies.has(key) },
              })
            ) {
              continue
            }
            fromRestored.push({
              id,
              attempt,
              saved: recordStopWithdrawal(state, key),
              settle: (isNamed) => {
                if (isNamed) return false
                state.withdrawalUnnamed(key)
                return true
              },
            })
          }
        }
        for (const withdrawal of stopped === undefined ? [] : named) {
          const { id, attempt } = withdrawal
          if (attempt === undefined) {
            fromHost.push({ given: withdrawal })
            continue
          }
          if (routing === undefined) continue
          const key = handledAttemptKey(id, attempt)
          fromHost.push({
            record: {
              id,
              attempt,
              saved: recordStopWithdrawal(routing.state, key),
              settle: settleStopWithdrawal(routing.state, key),
            },
          })
        }
        const elsewhere = new Set<string>()
        const elsewhereOf = new Map<string, string[]>()
        for (const { id, attempt } of [...fromQueue, ...fromRestored]) {
          const key = handledAttemptKey(id, attempt)
          elsewhere.add(key)
          const keys = elsewhereOf.get(id)
          if (keys === undefined) elsewhereOf.set(id, [key])
          else keys.push(key)
        }
        const namedIds = new Set(named.map(({ id }) => id))
        const covered = new Set([...namedIds, ...elsewhereOf.keys()])
        for (const [id, framed] of framedAttempt) {
          if (movedReplies.has(framed)) covered.add(id)
        }
        const unidentified: string[] = []
        for (const id of new Set(stopped)) {
          if (namedIds.has(id)) continue
          const held = new Map<
            string,
            Pick<WaitingPersonDelivery, "key" | "state" | "recordWithdrawal">
          >()
          const watched = new Map<
            string,
            Pick<WaitingPersonDelivery, "key" | "state" | "recordWithdrawal">
          >()
          const mayTake = (key: string): boolean =>
            input.unreadPersonMessages === undefined ||
            routing?.router.canWithdraw(key) === true
          const cannotTellPosting = (key: string): boolean =>
            routing?.router.cannotTellPosting?.(key) === true
          const unknownBy = new Set<"stop" | "tag" | "unread">()
          const candidates = new Set<string>()
          for (const entry of reservations) {
            if (
              entry.recipient === input.identity.id &&
              !elsewhere.has(entry.key) &&
              entry.delivery.id === id &&
              !waiting.has(entry) &&
              !entry.state.nativeWritten(entry.key) &&
              !entry.state.receiptConfirmed(entry.key) &&
              !cannotTellPosting(entry.key) &&
              mayTake(entry.key)
            ) {
              candidates.add(entry.key)
              const taken = answeredAs(entry.state, entry.key)
              if (taken === "held") held.set(entry.key, entry)
              else unknownBy.add(taken)
            }
          }
          if (routing !== undefined) {
            const { state } = routing
            for (const key of state.receiptAttempts()) {
              const command = state.command(key)
              if (
                held.has(key) ||
                elsewhere.has(key) ||
                parseAttemptKey(key)?.messageId !== id ||
                state.nativeWritten(key) ||
                state.receiptConfirmed(key) ||
                cannotTellPosting(key) ||
                (command !== undefined && command !== "queued") ||
                state.commandReplyPending(key) ||
                !mayTake(key)
              ) {
                continue
              }
              if (frameOwnsHandoff(key) && !reservedAtSnapshot.has(key)) continue
              candidates.add(key)
              const taken = answeredAs(state, key)
              if (taken !== "held") {
                unknownBy.add(taken)
                continue
              }
              held.set(key, {
                key,
                state,
                recordWithdrawal: () => recordStopWithdrawal(state, key),
              })
            }
            for (const key of routing.router.lateWatched?.(id) ?? []) {
              if (held.has(key) || elsewhere.has(key)) continue
              candidates.add(key)
              watched.set(key, {
                key,
                state,
                recordWithdrawal: () => recordStopWithdrawal(state, key),
              })
            }
          }
          for (const key of elsewhereOf.get(id) ?? []) candidates.add(key)
          if (candidates.size === 1) {
            for (const [key, entry] of watched) held.set(key, entry)
          }
          if (candidates.size > 1) {
            for (const [key, entry] of held) {
              if (!entry.state.transcriptUnread(key)) continue
              held.delete(key)
              leftUnknown.push(entry.state.stopLeftUnknown(key))
              unknownBy.add(entry.state.leftUnknownByStop(key) ? "stop" : "unread")
            }
          }
          if (held.size === 0) {
            if (covered.has(id)) continue
            if (
              candidates.size === 0 &&
              routing?.router.withdrawnLate?.(
                id,
                turn === undefined
                  ? "withdrawn by a stop"
                  : `withdrawn by a stop of turn ${turn}`,
              ) === true
            ) {
              continue
            }
            if (unknownBy.size > 0) {
              const reasons: string[] = []
              if (unknownBy.has("tag")) {
                reasons.push(
                  "the bridge's evidence cannot tie it to a write: a row or line under the message's id alone may be it",
                )
              }
              if (unknownBy.has("stop")) {
                reasons.push(
                  "a Stop left it unknown: its transcript read failed beside another candidate attempt of the message, whose line this may be",
                )
              } else if (unknownBy.has("unread")) {
                reasons.push(
                  "its transcript read failed beside another candidate attempt of the message, whose line this may be",
                )
              }
              input.stderr(
                `envoy-channel: the Legion bridge withdrew a line of message ${id}, whose unsettled attempt this Stop neither withdraws nor names: ${reasons.join("; ")}\n`,
              )
            } else unidentified.push(id)
            continue
          }
          for (const entry of held.values()) {
            const attempt = parseAttemptKey(entry.key)
            if (attempt === undefined) throw new Error(`Invalid held attempt: ${entry.key}`)
            fromBridge.push({
              id,
              attempt: attempt.attempt,
              saved: entry.recordWithdrawal(),
              settle: settleStopWithdrawal(entry.state, entry.key),
            })
          }
        }
        if (stopped !== undefined && routing !== undefined) {
          leftUnknown.push(routing.router.coverHanded())
        }
        stopHolds.delete(hold.promise)
        hold.resolve()
        const ordered: StopAnswerEntry[] = [
          ...fromHost,
          ...[...fromBridge, ...fromQueue, ...fromRestored].map((record) => ({ record })),
        ]
        if (routing !== undefined) {
          for (const entry of ordered) {
            if (!("record" in entry)) continue
            const { id, attempt } = entry.record
            recordedByStops.set(handledAttemptKey(id, attempt), routing.state)
          }
        }
        await Promise.all([
          ...ordered.flatMap((entry) => ("record" in entry ? [entry.record.saved] : [])),
          ...leftUnknown,
        ])
        const late = stopped !== undefined && pastSwitch
        const names: StopWithdrawal[] = []
        const givenUnnamed: string[] = []
        const answer = new Set<string>()
        let unnamed = 0
        let answerOwed = false
        for (const entry of ordered) {
          if (!("record" in entry)) {
            if (late) givenUnnamed.push(entry.given.id)
            else names.push(entry.given)
            continue
          }
          const { record } = entry
          const key = handledAttemptKey(record.id, record.attempt)
          if (
            !late &&
            !answer.has(key) &&
            names.length < AGENT_STREAM_LIMITS.withdrawnMessages
          ) {
            answer.add(key)
            names.push({ id: record.id, attempt: record.attempt })
          }
          const isNamed = answer.has(key)
          if (!isNamed) unnamed += 1
          if (record.settle(isNamed)) answerOwed = true
        }
        if (late) {
          const replies =
            unnamed === 0
              ? ""
              : `; each of the ${unnamed} withdrawals it recorded is answered with the Stop's error reply`
          const rows =
            givenUnnamed.length === 0
              ? ""
              : `, and no answer names the rows the mod withdrew of messages ${givenUnnamed.join(", ")}`
          input.stderr(
            `envoy-channel: a Stop's records were on disk only past its switch point, after which Dispatch may no longer take its answer, so it sends none${replies}${rows}\n`,
          )
        } else if (unnamed > 0) {
          input.stderr(
            `envoy-channel: a Stop withdrew ${unnamed} more messages than the ${AGENT_STREAM_LIMITS.withdrawnMessages} its answer can name; each is answered with the Stop's error reply\n`,
          )
        }
        for (const known of [namedByStops, recordedByStops]) {
          for (const [key, state] of known) {
            if (state.receiptConfirmed(key) || state.withdrawal(key) === undefined) {
              known.delete(key)
            }
          }
        }
        if (answerOwed) void routing?.router.recover()
        for (const id of unidentified) {
          input.stderr(
            `envoy-channel: the Legion bridge withdrew message ${id}, which no attempt this session holds accounts for; the Stop's answer leaves it out, and the bridge's own answer of its line settles it\n`,
          )
        }
        return late ? undefined : names
      } finally {
        stopHolds.delete(hold.promise)
        hold.resolve()
        disarmSwitch()
        leaveStopsInFlight()
      }
    },
  }
}

export function createChannelDelivery(input: ChannelDeliveryInput): ChannelDeliveryPath {
  const deliveryQueuePart = installDeliveryQueue(input)
  const { vars } = deliveryQueuePart
  const personQueuePart = installPersonQueue()
  const personRepliesPart = installPersonReplies(input, personQueuePart)
  const { inbox, queued, list, notification, waitingModRuns, notStarted } = deliveryQueuePart
  const { passOverLateBtw, bridgeWithdrew, savedAttempt } = personRepliesPart
  const { stopsInFlight } = personQueuePart
  return {
    enqueue({ subject, raw, late, frame, deliveryKey }, lifetime) {
      const recipient = input.identity.id
      const waitStart = new Date().toISOString()
      const rendered = renderInbound(raw, recipient, subject)
      if (rendered.skip) return vars.tail.then(() => false)
      const malformed = refuseMalformedDelivery({ input, vars, rendered, lifetime, recipient, savedAttempt })
      if (malformed !== undefined) return malformed
      if (late === true && passOverLateBtw(rendered))
        return vars.tail.then(() => "passed over" as const)
      const checkSession = (): void => {
        if (recipient !== input.identity.id) {
          throw new Error(
            `the delivery names session ${recipient}, and this process serves ${input.identity.id}`,
          )
        }
      }
      const checkRecipient = (): void => {
        if (!lifetime.isOpen()) throw new ClosedRelayError()
        checkSession()
      }
      let releaseQueue: (() => void) | undefined
      let endAnnouncement: (() => void) | undefined
      let endsAtStart = false
      let stopWaiting: (() => void) | undefined
      let gone = false
      const frameDone = Promise.withResolvers<void>()
      const { routing, entry, prepared, startHandoff, guardWrite } = startPersonDelivery({
        ...personQueuePart,
        ...personRepliesPart,
        input,
        rendered,
        lifetime,
        recipient,
        frame,
        checkRecipient,
        frameDone: frameDone.promise,
        waitStart,
        started: () => {
          gone = true
          releaseQueue?.()
          stopWaiting?.()
          if (endsAtStart) endAnnouncement?.()
        },
      })
      const announce = (write: PreparedChannelHandoff | undefined): void => {
        const delivery = rendered.delivery
        if (gone || endAnnouncement !== undefined || entry?.withdrawn === true) return
        if (input.notifier.announce === undefined || delivery === undefined) return
        if (write !== undefined && "settle" in write) return
        const eventId = rendered.envelope?.event_id
        let id: string | undefined
        if (write === undefined) {
          if (!isUserTurnCandidate(rendered) || eventId === undefined) return
          id = eventId
        } else id = write.modRun === true ? eventId : delivery.id
        endsAtStart = write?.modRun === true
        endAnnouncement = input.notifier.announce({
          ...(id === undefined ? {} : { id }),
          nativeAttempt: { messageId: delivery.id, attempt: delivery.attempt },
          waitStart,
        })
      }
      let blocked = false
      const announceBlocked = (): void => {
        if (blocked) return
        blocked = true
        void (prepared ?? Promise.resolve(undefined)).then(announce, () => undefined)
      }
      if (input.notifier.announce !== undefined && rendered.delivery !== undefined) {
        notStarted.add(announceBlocked)
        if (waitingModRuns.size > 0) announceBlocked()
      }
      const run = queued<ChannelDeliveryResult>(async (release, earlier) => {
        releaseQueue = release
        notStarted.delete(announceBlocked)
        const turn = prepared === undefined ? undefined : await prepared
        const refusal = await entry?.admission
        const step = personTurnStep({ entry, write: turn, refusal })
        if ("early" in step) return step.early
        const { write } = step
        if (write !== undefined && write.modRun === true) {
          announce(write)
          const waits = {}
          waitingModRuns.add(waits)
          stopWaiting = () => waitingModRuns.delete(waits)
          for (const queuedBehind of notStarted) queuedBehind()
          await earlier
        }
        checkRecipient()
        const shown =
          write === undefined
            ? await readWholeBody({ input, rendered, raw, subject, recipient })
            : rendered
        const outcome =
          write === undefined
            ? await guardWrite(async () => {
                startHandoff()
                input.deliveryWritten?.(deliveryKey)
                const card = { ...notification(shown, shown.content, frame), waitStart }
                return shown.envelope !== undefined && input.notifier.card !== undefined
                  ? input.notifier.card(card)
                  : input.notifier.notification(card, deliveryKey)
              }).catch(async (error: unknown) => {
                if (
                  error instanceof InboxLegacyConflictError &&
                  (error.code === "transcript_unread" || error.code === "legacy_unknown") &&
                  isUserTurnCandidate(rendered) &&
                  recipient === input.identity.id &&
                  (await routing?.router.answerCardCannotTell?.(rendered.delivery)) === true
                ) {
                  return "refused" as const
                }
                throw error
              })
            : await write.handoff()
        if (typeof outcome === "object" && "settlement" in outcome) {
          return {
            settlement: outcome.settlement.then((end) => {
              if (end !== "taken") return end
              list(rendered)
              return true as const
            }),
          }
        }
        if (typeof outcome === "object" && outcome.outcome === "held") {
          return {
            settlement: outcome.decided.then(() => {
              recordShownTake({ input, rendered, recipient, write, outcome: "taken" })
              list(rendered)
              return true as const
            }),
          }
        }
        if (typeof outcome === "object") {
          const withdrawn = withdrawnPersonMessage({ rendered, write, outcome })
          return await bridgeWithdrew(withdrawn, recipient, outcome.reason)
        }
        if (outcome === "withdrawn" || outcome === "refused") return outcome
        checkSession()
        recordShownTake({ input, rendered, recipient, write, outcome })
        list(rendered)
        return true
      })
      const leaveQueue = (): void => {
        gone = true
        notStarted.delete(announceBlocked)
        stopWaiting?.()
        endAnnouncement?.()
      }
      void run.then(leaveQueue, leaveQueue)
      void run.then(
        (outcome) => {
          if (typeof outcome === "object") {
            void outcome.settlement.then(() => frameDone.resolve(), () => frameDone.resolve())
          } else frameDone.resolve()
        },
        () => frameDone.resolve(),
      )
      return reservedDeliveryResult({ ...personQueuePart, entry, run })
    },
    async stopsSettled() {
      if (stopsInFlight.size > 0) await Promise.all(stopsInFlight)
    },
    markWaitingPersonMessages(turn) {
      return markWaitingMessages({ ...personQueuePart, ...personRepliesPart, input }, turn)
    },
    notice(content, addressed) {
      const written = queued(async (release) => {
        if (input.stopping?.() === true) return undefined
        if (addressed !== undefined && addressed !== input.identity.id) {
          throw new Error(
            `the notice names session ${addressed}, and this process serves ${input.identity.id}`,
          )
        }
        release()
        return (
          (input.notifier.card !== undefined
            ? await input.notifier.card({ content })
            : await input.notifier.notification({ content })) ?? undefined
        )
      })
      return written.then(untilTaken)
    },
    status(content) {
      return queued(async () => {
        if (input.stopping?.() === true) return
        if (input.notifier.card !== undefined) {
          await input.notifier.card({ content, status: true })
        } else {
          await input.notifier.notification({ content, status: true })
        }
      })
    },
    inbox() {
      return [...inbox]
    },
  }
}

const REDIAL_FLUSH_RETRY_MS = 250
const UNREAD_TRANSCRIPT_RETRY_MS = 1_000

const START_CLOSED = "the NATS connection closed before its subscriptions reached the server"

interface LostConnection {
  readonly closeError: unknown
  dialError: unknown
}

function lostConnectionReason(lost: LostConnection): string {
  const why = lost.closeError ?? lost.dialError
  return why === undefined ? "it closed and named no error" : natsFailureReason(why)
}

interface ClosedBeforeFlush {
  readonly error: unknown
}

function closedStart(closed: ClosedBeforeFlush): Error {
  return closed.error === undefined
    ? new Error(START_CLOSED)
    : new Error(`${START_CLOSED}: ${natsFailureReason(closed.error)}`)
}

const CLOSE_ERROR_WAIT_MS = 1_000

async function closeErrorOf(connection: ChannelConnection): Promise<unknown> {
  const waited = Promise.withResolvers<undefined>()
  const timer = setTimeout(() => waited.resolve(undefined), CLOSE_ERROR_WAIT_MS)
  try {
    return await Promise.race([
      connection.closed().then(
        (error) => error,
        (error: unknown) => error,
      ),
      waited.promise,
    ])
  } finally {
    clearTimeout(timer)
  }
}

async function flushThroughRedials(
  connection: ChannelConnection,
  signal: AbortSignal | undefined,
): Promise<ClosedBeforeFlush | undefined> {
  const ended = Promise.withResolvers<"stopping" | "closed">()
  const check = (): void => {
    if (signal?.aborted === true) ended.resolve("stopping")
    else if (connection.isClosed()) ended.resolve("closed")
  }
  const watch = setInterval(check, REDIAL_FLUSH_RETRY_MS)
  signal?.addEventListener("abort", check)
  try {
    for (;;) {
      check()
      const attempt = connection.flush().then(
        () => ({ flushed: true as const }),
        (error: unknown) => ({ flushed: false as const, error }),
      )
      const outcome = await Promise.race([attempt, ended.promise])
      if (outcome === "stopping") throw new Error(START_STOPPING)
      if (outcome === "closed") return { error: undefined }
      if (outcome.flushed) {
        if (signal?.aborted === true) throw new Error(START_STOPPING)
        return undefined
      }
      check()
      if (signal?.aborted === true) throw new Error(START_STOPPING)
      if (connection.isClosed()) return { error: outcome.error }
      const waited = await Promise.race([
        Bun.sleep(REDIAL_FLUSH_RETRY_MS).then(() => "asked again" as const),
        ended.promise,
      ])
      if (waited === "stopping") throw new Error(START_STOPPING)
      if (waited === "closed") return { error: outcome.error }
    }
  } finally {
    clearInterval(watch)
    signal?.removeEventListener("abort", check)
  }
}

interface ChannelSessionStateOf<Routing> {
  directSubject: LegacyAgentSubject
  connection: ChannelConnection
  followSession: (() => Promise<void>) | undefined
  connectionLost: LostConnection | undefined
  routing: Routing | undefined
  heldRole: string | undefined
  shuttingDown: boolean
  registryWrites: Promise<unknown>
  stateWriter: ReplayStateWriter | undefined
  handoffDeliveryPending: boolean
  relay: Relay | undefined
  shortRegistryKeys: Map<string, string> | undefined
  roleTransferFrom: string | undefined
  regained: RoleRegainHook | undefined
  roleTransferFailureReported: boolean
  registrationFailed: boolean
}

type ChannelSessionState = ChannelSessionStateOf<UserTurnRouting>

function newChannelSessionState(
  initial: Pick<
    ChannelSessionState,
    "directSubject" | "connection" | "followSession" | "shuttingDown"
  >,
): ChannelSessionState {
  return {
    directSubject: initial.directSubject,
    connection: initial.connection,
    followSession: initial.followSession,
    connectionLost: undefined,
    routing: undefined,
    heldRole: undefined,
    shuttingDown: initial.shuttingDown,
    registryWrites: Promise.resolve(),
    stateWriter: undefined,
    handoffDeliveryPending: false,
    relay: undefined,
    shortRegistryKeys: undefined,
    roleTransferFrom: undefined,
    regained: undefined,
    roleTransferFailureReported: false,
    registrationFailed: false,
  }
}

interface ChannelSessionLaterOf<Turns> {
  closingRelays: Map<string, { readonly closed: Promise<void>; readonly turns: Turns | undefined }>
  openRelay: (
    sessionID: string,
    state: ReplayStateWriter,
    restored: ConsumerDeliverySnapshot | undefined,
  ) => void
  registrations: RegistrationLane<SubscribeResult | undefined>
  heartbeat: (fromRetry?: boolean) => Promise<void>
}

type ChannelSessionLater = ChannelSessionLaterOf<UserTurnState>

interface DispatchRepliesContext {
  readonly identity: Pick<SessionIdentity, "id" | "directory">
  readonly options: Pick<DispatchSessionOptions, "userAgent" | "configFile">
}

function dispatchReplies(context: DispatchRepliesContext) {
  const { identity, options } = context
  const userAgent = options.userAgent ?? CLAUDE_ENVOY_USER_AGENT
  const reply: UserTurnRouterOptions["reply"] = (target, result, acceptingSessionId) =>
    postDispatchReply(identity, options.configFile, target, result, userAgent, acceptingSessionId)
  const deliveryReply: ChannelReply = (target, result, recipient) =>
    postDispatchReply(
      { id: recipient, directory: identity.directory },
      options.configFile,
      target,
      result,
      userAgent,
      recipient,
    )
  return { reply, deliveryReply }
}

interface ClaudeStopOption {
  readonly claudeStop?: ClaudeStopHost
}

export type ChannelSessionOptions = DispatchSessionOptions & ClaudeStopOption

interface TerminalModContext {
  readonly options: ClaudeStopOption
}

function terminalModOf(context: TerminalModContext): ModStopSession | undefined {
  const { options } = context
  const terminalMod =
    options.claudeStop?.inboxSocket === undefined ? options.claudeStop?.tmux?.mod : undefined
  return terminalMod
}

interface PersonTurnSetupContext {
  readonly options: Pick<DispatchSessionOptions, "stateDirectory">
  readonly sessionStderr: (line: string) => void
}

function personTurnSetup(context: PersonTurnSetupContext) {
  const { options, sessionStderr } = context
  const landing = pendingWrites()
  const routers = new Set<UserTurnRouting["router"]>()
  const taken = (take: TakenMessage): Promise<void> =>
    landing.track(
      recordTakenMessage(options.stateDirectory, take).catch((error: unknown) => {
        sessionStderr(`envoy-channel: could not record message take — ${messageFor(error)}\n`)
      }),
    )
  return { landing, routers, taken }
}

type PersonTurnSetup = ReturnType<typeof personTurnSetup>

interface PersonStopInputContext {
  readonly options: ClaudeStopOption
  readonly terminalMod: ModStopSession | undefined
}

function personStopInput(
  context: PersonStopInputContext,
): Pick<ChannelDeliveryInput, "bridgeQueue" | "unreadPersonMessages"> {
  const { options, terminalMod } = context
  return {
    bridgeQueue: options.claudeStop !== undefined && bridgeSupportsStop(options.claudeStop),
    ...(terminalMod === undefined
      ? {}
      : { unreadPersonMessages: async () => (await terminalMod.stopState()).unread }),
  }
}

interface TurnStopContext {
  readonly options: ClaudeStopOption
  readonly identity: Pick<SessionIdentity, "id">
  readonly delivery: Pick<ChannelDeliveryPath, "markWaitingPersonMessages">
  readonly sessionStderr: (line: string) => void
}

function startTurnStop(context: TurnStopContext) {
  const { options, identity, delivery, sessionStderr } = context
  const turnStopLifetime = options.claudeStop === undefined ? undefined : new AbortController()
  const turnStop =
    options.claudeStop === undefined
      ? undefined
      : createClaudeStop({
          ...options.claudeStop,
          sessionId: () => identity.id,
          markWaiting: delivery.markWaitingPersonMessages,
          log: sessionStderr,
          signal: turnStopLifetime?.signal,
        })
  return { turnStopLifetime, turnStop }
}

export const claudeTurnStopParts: ChannelTurnStopParts<ClaudeStopHost, ModStopSession> = {
  terminalMod: terminalModOf,
  stopInput: personStopInput,
  start: startTurnStop,
}

interface HandoffFileContext {
  readonly options: Pick<DispatchSessionOptions, "handoffPid" | "stateDirectory">
}

function handoffFileOf(context: HandoffFileContext): string | undefined {
  const { options } = context
  return options.handoffPid === undefined
    ? undefined
    : sessionHandoffFile(options.stateDirectory, options.handoffPid)
}

function installChannelSetup<Host extends object, Mod>(
  options: DispatchSessionOptions & { readonly claudeStop?: Host },
  later: ChannelSessionLater,
  turnStopParts: ChannelTurnStopParts<Host, Mod> | undefined,
) {
  const openRelay: ChannelSessionLater["openRelay"] = (...args) => later.openRelay(...args)
  const { identity } = options
  const directSubject = legacyAgentSubject(identity.id)
  const connection = options.connection
  const followSession = options.followSession
  const lostConnections = new WeakSet<ChannelConnection>()
  const watchedConnections = new WeakSet<ChannelConnection>()
  const { reply, deliveryReply } = dispatchReplies({ identity, options })
  const userTopics = new Set<string>()
  const vars = newChannelSessionState({
    directSubject,
    connection,
    followSession,
    shuttingDown: options.startSignal?.aborted === true,
  })
  options.startSignal?.addEventListener(
    "abort",
    () => {
      vars.shuttingDown = true
    },
    { once: true },
  )
  const sessionStderr = gatedStderr(() => vars.shuttingDown)
  const terminalMod = turnStopParts?.terminalMod({ options })
  const { landing, routers, taken } = personTurnSetup({ options, sessionStderr })
  const delivery = createChannelDelivery({
    identity,
    notifier: options.notifier,
    taken,
    reply: deliveryReply,
    tell: (notice, addressed) => tell(notice, addressed),
    routing: () => vars.routing,
    deliveryWritten: options.deliveryWritten,
    dispatch: options.dispatch,
    ...(turnStopParts === undefined
      ? { bridgeQueue: false }
      : turnStopParts.stopInput({ options, terminalMod })),
    stderr: sessionStderr,
    stopping: () => vars.shuttingDown,
  })
  const { turnStopLifetime, turnStop } = turnStopParts?.start({
    options,
    identity,
    delivery,
    sessionStderr,
  }) ?? { turnStopLifetime: undefined, turnStop: undefined }
  const showNotice = (content: string, addressed?: string): Promise<void> =>
    vars.shuttingDown ? Promise.resolve() : delivery.notice(content, addressed)
  const noticeOnceRead = async (notice: string, addressed: string): Promise<void> => {
    for (;;) {
      try {
        return await delivery.notice(notice, addressed)
      } catch (error) {
        if (!(error instanceof StartupDeferral)) throw error
      }
      await new Promise((resolve) => setTimeout(resolve, UNREAD_TRANSCRIPT_RETRY_MS))
    }
  }
  const tell: TellSession = (notice, addressed) => {
    if (vars.shuttingDown || addressed !== identity.id) return
    const telling = options.notifier.note?.(notice) ?? noticeOnceRead(notice, addressed)
    telling.catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: the session was not told of an answer that Dispatch did not store — ${messageFor(error)}\n`,
      )
    })
  }
  const showStatus = (content: string): Promise<void> =>
    vars.shuttingDown ? Promise.resolve() : delivery.status(content)
  const handoffFile = handoffFileOf({ options })

  const serialized = <T>(write: () => Promise<T>): Promise<T> => {
    const result = vars.registryWrites.then(() => write())
    vars.registryWrites = result.catch(() => undefined)
    return result
  }

  const settleMs = options.registrationSettleMs ?? REGISTRATION_SETTLE_MS

  const shutdownSettleMs = Math.min(settleMs, SHUTDOWN_SETTLE_MS)

  const deregister = async (
    sessionID: string,
    settleFor = settleMs,
    timeoutMs?: number,
  ): Promise<void> => {
    await later.registrations.deregister(
      sessionID,
      () =>
        options.client.unregisterSession({
          sessionID,
          clientInstanceID: options.clientInstanceID,
          ...(timeoutMs === undefined ? {} : { timeoutMs }),
        }),
      settleFor,
    )
  }

  const dedupe = createDeliveryDedupe()
  let ledgerBound: string | undefined

  const tellGapNotice = (notice: ConsumerGapNotice): void => {
    showNotice(gapNoticeText(notice)).catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: ${notice.message} (the session could not be told — ${messageFor(error)})\n`,
      )
    })
  }

  const ledger: DeliveryLedger = createDeliveryLedger({
    host: {
      sessionID: () => (vars.shuttingDown || ledgerBound !== identity.id ? undefined : identity.id),
      followedSubjects: () => replayFollowedSubjects(vars.directSubject, userTopics),
      showFailureNotice: (addressed, notice) =>
        showNotice(envoyNoticeText(failureNoticeFields(notice)), addressed),
      failureNoticeFailed: (notice, error) => {
        sessionStderr(
          `envoy-channel: message ${notice.eventId} from ${notice.sender} was not shown, nor was the notice naming it — ${messageFor(error)}\n`,
        )
      },
      log: (message, error) => {
        sessionStderr(
          `envoy-channel: ${message}${error === undefined ? "" : ` — ${messageFor(error)}`}\n`,
        )
      },
      write: (change) => vars.stateWriter?.ledger(change.snapshot()),
    },
  })

  const transcriptHoldsSend = async (
    sessionID: string,
    send: DispatchDelivery,
  ): Promise<boolean> => {
    if (vars.routing?.state.nativeWritten(handledAttemptKey(send.id, send.attempt)) === true) return true
    const read = options.nativeUserRows
    if (read === undefined) return false
    try {
      const rows = await read(sessionID)
      return (
        rows.has(inboxAttemptUUID({ messageId: send.id, attempt: send.attempt })) ||
        rows.has(inboxUserUUID(send.id))
      )
    } catch (error) {
      sessionStderr(`envoy-channel: ${nativeWritesUnread(error)}\n`)
      return false
    }
  }

  const reportFailed = async (
    sessionID: string,
    envelope: FailureNoticeEnvelope,
    error: unknown,
  ): Promise<boolean> => {
    if (!(error instanceof PersonSendFailedError)) {
      return await ledger.liveFailed(sessionID, envelope, error)
    }
    const send = error.delivery
    if (await transcriptHoldsSend(sessionID, send)) {
      sessionStderr(
        `envoy-channel: the transcript holds a row of Dispatch message ${send.id}, so no notice of its frame is shown\n`,
      )
      return await ledger.recordDeliveredFor(sessionID, envelope)
    }
    const { cause } = error
    const drop =
      cause instanceof InboxDropError || cause instanceof InboxGiveUpError ? cause.drop : undefined
    const replied =
      drop !== undefined &&
      identity.id === sessionID &&
      (await vars.routing?.router.answerGivenUp?.(send, drop)) === true
    const summary = `a person's message, Dispatch message ${send.id} attempt ${send.attempt}; its words are not shown here`
    const told = await ledger.liveFailed(
      sessionID,
      { ...envelope, payload_summary: summary },
      cause,
      { messageId: send.id, attempt: send.attempt },
    )
    return replied || told
  }

  const frameFailure = (owner: Relay, frame: ConsumerFrame, error: unknown): unknown => {
    const rendered = renderInbound(frame.data, owner.sessionID, frame.subject)
    return isUserTurnCandidate(rendered)
      ? new PersonSendFailedError(rendered.delivery, error)
      : error
  }

  const restoreDelivery = async (): Promise<readonly string[]> => {
    const sessionId = identity.id
    const file = replayStateFile(options.stateDirectory, sessionId)
    const snapshot = await readReplayState(file).catch((error: unknown): ReplayStateFile => {
      sessionStderr(
        `envoy-channel: could not read the delivery state (${messageFor(error)}); this session's record starts over\n`,
      )
      return { ledger: [] }
    })
    ledger.restore(snapshot)
    vars.stateWriter = replayStateWriter(file, snapshot)
    openRelay(sessionId, vars.stateWriter, snapshot.consumer)
    ledgerBound = sessionId
    return rememberedTopics(snapshot.state?.topics)
  }

  return {
    vars,
    identity,
    lostConnections,
    watchedConnections,
    reply,
    userTopics,
    sessionStderr,
    landing,
    routers,
    taken,
    delivery,
    turnStopLifetime,
    turnStop,
    showNotice,
    tell,
    showStatus,
    handoffFile,
    serialized,
    shutdownSettleMs,
    deregister,
    dedupe,
    tellGapNotice,
    ledger,
    reportFailed,
    frameFailure,
    restoreDelivery,
  }
}

type ChannelSetupPart = ReturnType<typeof installChannelSetup>

type TurnRestoreScope = Pick<PersonTurnSetup, "routers" | "taken"> & {
  readonly identity: Pick<SessionIdentity, "id">
  readonly reply: UserTurnRouterOptions["reply"]
  readonly tell: TellSession
  readonly delivery: ChannelDeliveryPath
  readonly sessionStderr: (line: string) => void
}

function installTurnRestore(
  options: DispatchSessionOptions,
  scope: TurnRestoreScope,
  vars: ChannelSessionState,
  later: ChannelSessionLater,
) {
  const { identity, reply, tell, sessionStderr, routers, taken, delivery } = scope
  const rowSyncs = new Set<NativeRowSync>()
  const restoreTurns = async (): Promise<void> => {
    vars.routing = undefined
    const build = options.router
    if (build === undefined) return
    const route = (state: UserTurnState): UserTurnRouting => {
      const router = build(state, reply, taken, tell, delivery.stopsSettled)
      routers.add(router)
      return { router, state }
    }
    const closing = later.closingRelays.get(identity.id)?.turns
    if (closing !== undefined) {
      vars.routing = route(closing)
      return
    }
    const sessionId = identity.id
    const file = userTurnStateFile(options.stateDirectory, sessionId)
    const restored = await readUserTurnState(file).catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: could not read this session's record of the messages it took (${messageFor(error)}); its messages arrive as cards\n`,
      )
      return undefined
    })
    if (restored === undefined || identity.id !== sessionId) return
    for (const row of restored.rows) {
      taken({ sessionId: identity.id, messageId: row.message_id })
    }
    let nativeRows: ReadonlySet<string> | UnreadNativeRows | undefined
    const { nativeUserRows } = options
    if (
      nativeUserRows !== undefined &&
      (restoredNativeCandidates(restored).length > 0 ||
        (options.receiptBridge === true
          ? lateRowsUnread(restored)
          : restoredTakesPending(restored)))
    ) {
      const checkSessionId = (): void => {
        if (identity.id !== sessionId) {
          throw new Error(`this session moved from ${sessionId} to ${identity.id}`)
        }
      }
      const read = async (): Promise<ReadonlySet<string>> => {
        checkSessionId()
        const rows = await nativeUserRows(sessionId)
        checkSessionId()
        return rows
      }
      try {
        nativeRows = await read()
      } catch (error) {
        sessionStderr(`envoy-channel: ${nativeWritesUnread(error)}\n`)
        nativeRows = { read }
      }
    }
    if (identity.id !== sessionId) return
    const rowSync = options.nativeRowSync?.(sessionId)
    if (rowSync !== undefined) rowSyncs.add(rowSync)
    const state = userTurnState(file, restored, undefined, nativeRows, rowSync, {
      receiptBridge: options.receiptBridge === true,
      warn: (text) => sessionStderr(`envoy-channel: ${text}\n`),
    })
    vars.routing = route(state)
    void vars.routing.router.recover()
  }

  return { restoreTurns, rowSyncs }
}

type TurnRestorePart = ReturnType<typeof installTurnRestore>

interface RelayHandoff {
  readonly frame: ConsumerFrame
  readonly claim: DeliveryClaim
  handed: boolean
  replyOnClose: ReplyOnClose | undefined
  closing?: Promise<void>
}

interface Relay {
  readonly sessionID: string
  readonly delivery: ConsumerDelivery
  readonly handoffs: Set<RelayHandoff>
  readonly state: ReplayStateWriter
  subscription: ChannelTopicSubscription | undefined
  stopped: { readonly error: unknown } | undefined
}

interface TurnRoutingContext {
  readonly vars: Pick<ChannelSessionState, "routing">
}

function routedTurnState(context: TurnRoutingContext): UserTurnState | undefined {
  const { vars } = context
  return vars.routing?.state
}

interface HeldRolesContext {
  readonly vars: Pick<ChannelSessionState, "heldRole">
}

function heldRoles(context: HeldRolesContext): readonly string[] {
  const { vars } = context
  return vars.heldRole === undefined ? [] : [vars.heldRole]
}

interface TitleStampContext {
  readonly options: Pick<DispatchSessionOptions, "stampTitle">
  readonly identity: Pick<SessionIdentity, "id">
  readonly sessionStderr: (line: string) => void
}

function sessionTitleStamp(context: TitleStampContext): (title: string) => void {
  const { options, identity, sessionStderr } = context
  let stampedTitle: { readonly sessionID: string; readonly title: string } | undefined
  let stampFailureReported = false
  return (title) => {
    if (
      options.stampTitle !== undefined &&
      title !== "" &&
      (stampedTitle?.sessionID !== identity.id || stampedTitle.title !== title)
    ) {
      try {
        options.stampTitle(identity.id, title)
        stampedTitle = { sessionID: identity.id, title }
        stampFailureReported = false
      } catch (error) {
        if (!stampFailureReported) {
          stampFailureReported = true
          sessionStderr(
            `envoy-channel: could not write the session title for the dispatch command (${messageFor(error)}); retrying every heartbeat, and the command names this session by its id\n`,
          )
        }
      }
    }
  }
}

interface TitleReadContext {
  readonly options: Pick<DispatchSessionOptions, "title">
  readonly identity: Pick<SessionIdentity, "id">
}

function sessionTitleOf(context: TitleReadContext): string {
  const { options, identity } = context
  return options.title?.(identity.id) ?? ""
}

function installRelay(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart,
  vars: ChannelSessionState,
  later: ChannelSessionLater,
) {
  const {
    identity,
    userTopics,
    sessionStderr,
    delivery,
    showNotice,
    showStatus,
    serialized,
    dedupe,
    tellGapNotice,
    ledger,
    reportFailed,
    frameFailure,
    restoreDelivery,
  } = scope
  const heartbeat: ChannelSessionLater["heartbeat"] = (...args) => later.heartbeat(...args)

  const closingRelays = new Map<
    string,
    { readonly closed: Promise<void>; readonly turns: UserTurnState | undefined }
  >()
  later.closingRelays = closingRelays
  const relayOpen = (owner: Relay): boolean =>
    !vars.shuttingDown && vars.relay === owner && owner.sessionID === identity.id
  const closedRelayRefusal = (): CloseRefusal => (vars.shuttingDown ? "shutdown" : "switch")

  const closeRemovedSubscriptions = async (frame: ConsumerFrame): Promise<void> => {
    await closeReplayedRemoval(frame, {
      sessionID: identity.id,
      relay: vars.relay?.sessionID === identity.id ? vars.relay.delivery : undefined,
      close: (topic) => userTopics.delete(topic),
      unregister: unfollowRemovedTopics,
      followedChanged: (closed) => ledger.followedChanged(closed),
    })
  }

  const finishClosedHandoff = (
    handoff: RelayHandoff,
    refusal: CloseRefusal,
  ): Promise<void> | undefined => {
    if (!handoff.handed) handoff.claim.release()
    if (handoff.replyOnClose === undefined) {
      handoff.frame.nak(refusal)
      return undefined
    }
    handoff.closing ??= handoff
      .replyOnClose()
      .then((answer) => (answer === "nak" ? handoff.frame.nak(refusal) : handoff.frame.done()))
    return handoff.closing
  }

  const settleGivenUp = async (
    owner: Relay,
    frame: ConsumerFrame,
    error: InboxGiveUpError,
  ): Promise<void> => {
    sessionStderr(`envoy-channel: ${error.message}; this session gets its failure notice\n`)
    const { envelope } = renderInbound(frame.data, owner.sessionID, frame.subject)
    const told =
      envelope !== undefined &&
      (await reportFailed(owner.sessionID, envelope, frameFailure(owner, frame, error)))
    if (!told) {
      frame.nak()
      return
    }
    frame.done()
    owner.delivery.persist()
  }

  const recoveryOwns = (owner: Relay, frame: ConsumerFrame, error: unknown): boolean => {
    const state = vars.routing?.state
    if (state === undefined) return false
    if (
      (error instanceof InboxDropError || error instanceof InboxGiveUpError) &&
      error.drop !== undefined
    ) {
      return false
    }
    const rendered = renderInbound(frame.data, owner.sessionID, frame.subject)
    if (!isUserTurnCandidate(rendered)) return false
    const key = handledAttemptKey(rendered.delivery.id, rendered.delivery.attempt)
    return state.canRecover(key) && !state.nativeWritten(key)
  }

  const deliverRelayed = async (owner: Relay, frame: ConsumerFrame): Promise<void> => {
    if (!relayOpen(owner)) {
      frame.nak(closedRelayRefusal())
      return
    }
    await closeRemovedSubscriptions(frame)
    if (!relayOpen(owner)) {
      frame.nak(closedRelayRefusal())
      return
    }
    const identityOf = deliveryIdentity(frame.data)
    const claim = dedupe.claim(identityOf)
    if (claim === undefined) {
      frame.done()
      return
    }
    const handoff: RelayHandoff = { frame, claim, handed: false, replyOnClose: undefined }
    owner.handoffs.add(handoff)
    let outcome: ChannelDeliveryOutcome | RelaySettlement
    try {
      const queued = delivery.enqueue(
        {
          subject: frame.subject,
          raw: frame.data,
          late: frame.late,
          frame,
          deliveryKey: identityOf?.dedupe_key,
        },
        {
          isOpen: () => relayOpen(owner),
          started: () => {
            handoff.handed = true
            handoff.replyOnClose = undefined
          },
          replyOnClose: (reply) => {
            handoff.replyOnClose = reply
          },
        },
      )
      frame.release()
      const result = await queued
      outcome = typeof result === "object" ? await result.settlement : result
    } catch (error) {
      if (error instanceof ClosedRelayError) {
        await finishClosedHandoff(handoff, closedRelayRefusal())
        return
      }
      claim.release()
      if (error instanceof StartupDeferral) {
        frame.nak("startup_deferral")
        return
      }
      if (recoveryOwns(owner, frame, error)) {
        frame.nak()
        return
      }
      if (error instanceof TerminalAdmissionUnansweredError) {
        sessionStderr(
          `envoy-channel: frame ${frame.streamSeq} waits for Claude Code's mod, which did not answer the admission read; it comes again — ${messageFor(error.cause)}\n`,
        )
        frame.nak()
        return
      }
      if (error instanceof InboxGiveUpError) {
        await settleGivenUp(owner, frame, error)
        return
      }
      if (
        error instanceof InboxUnrecordedSendError ||
        error instanceof InboxUnansweredError ||
        error instanceof UserTurnUndecidedError
      ) {
        frame.nak()
        return
      }
      throw frameFailure(owner, frame, error)
    } finally {
      owner.handoffs.delete(handoff)
    }
    if (outcome === "withdrawn" || outcome === "refused" || outcome === "passed over") {
      claim.settle()
      frame.done()
      owner.delivery.persist()
      return
    }
    if (outcome !== true) {
      claim.release()
      if (outcome === "nak") frame.nak("other")
      else if (outcome === false && !handoff.handed && !relayOpen(owner))
        frame.nak(closedRelayRefusal())
      else frame.done()
      return
    }
    if (identityOf !== undefined) await ledger.recordDeliveredFor(owner.sessionID, identityOf)
    claim.settle()
    frame.done()
    owner.delivery.persist()
  }

  const openRelay = (
    sessionID: string,
    state: ReplayStateWriter,
    restored: ConsumerDeliverySnapshot | undefined,
  ): void => {
    closeRelay()
    const consumer: ConsumerDelivery = createConsumerDelivery({
      sessionID,
      ledger: { delivered: ledger.delivered, liveFailed: reportFailed },
      host: {
        deliver: (frame) => deliverRelayed(owner, frame),
        gap: tellGapNotice,
        log: (message, error) => {
          sessionStderr(
            `envoy-channel: ${message}${error === undefined ? "" : ` — ${messageFor(error)}`}\n`,
          )
        },
      },
      publish: (reply, body) => vars.connection.publish(reply, encoder.encode(body)),
      persist: (snapshot) => {
        if (vars.relay !== owner) return false
        state.consumer(snapshot).catch((error: unknown) => {
          sessionStderr(
            `envoy-channel: could not persist the consumer delivery state — ${messageFor(error)}\n`,
          )
        })
        return true
      },
    })
    if (restored !== undefined) consumer.restore(restored)
    const owner: Relay = {
      sessionID,
      delivery: consumer,
      handoffs: new Set(),
      state,
      subscription: undefined,
      stopped: undefined,
    }
    vars.relay = owner
    subscribeRelay(owner)
  }
  later.openRelay = openRelay

  const subscribeRelay = (owner: Relay): void => {
    if (vars.connection.isClosed()) {
      owner.subscription = undefined
      return
    }
    const subscription = vars.connection.subscribe(owner.delivery.subject)
    owner.subscription = subscription
    owner.stopped = undefined
    void pumpRelay(owner, subscription)
  }

  const pumpRelay = async (owner: Relay, subscription: ChannelTopicSubscription): Promise<void> => {
    try {
      for await (const message of subscription) {
        owner.delivery.receive(message)
      }
    } catch (error) {
      sessionStderr(
        `envoy-channel: the relay subscription of ${owner.sessionID} stopped — ${natsFailureReason(error)}\n`,
      )
      if (owner.subscription !== subscription) return
      owner.subscription = undefined
      owner.stopped = { error }
      if (vars.shuttingDown || vars.relay !== owner) return
      registrations.register().catch(() => {
        vars.registrationFailed = true
      })
    }
  }

  const resubscribeRelay = async (): Promise<void> => {
    const owner = vars.relay
    const previous = owner?.stopped
    if (owner === undefined || previous === undefined || owner.sessionID !== identity.id) return
    if (vars.connectionLost !== undefined || vars.connection.isClosed()) return
    try {
      subscribeRelay(owner)
    } catch (error) {
      owner.stopped = { error }
      return
    }
    const taken = owner.subscription
    const confirmed = await withTimeout(
      vars.connection.flush(),
      options.handoffFlushTimeoutMs ?? HANDOFF_FLUSH_TIMEOUT_MS,
      "flushing NATS",
    ).then(
      () => true,
      () => false,
    )
    await nextTurn()
    if (vars.relay !== owner || owner.subscription !== taken) return
    if (!confirmed) {
      taken?.unsubscribe()
      owner.subscription = undefined
      owner.stopped = previous
      return
    }
    owner.delivery.beginEpoch()
  }

  function closeRelay(): void {
    const owner = vars.relay
    if (owner === undefined) return
    const refusal = closedRelayRefusal()
    vars.relay = undefined
    owner.subscription?.unsubscribe()
    owner.subscription = undefined
    const settling: Promise<void>[] = []
    for (const handoff of owner.handoffs) {
      const pending = finishClosedHandoff(handoff, refusal)
      if (pending !== undefined) settling.push(pending)
    }
    if (settling.length === 0) {
      owner.delivery.close(refusal)
      return
    }
    const previous = closingRelays.get(owner.sessionID)
    const closed = Promise.allSettled(settling).then(() => {
      owner.delivery.close(refusal)
      return previous?.closed
    })
    closingRelays.set(owner.sessionID, { closed, turns: routedTurnState({ vars }) })
    void closed.then(() => {
      if (closingRelays.get(owner.sessionID)?.closed !== closed) return
      closingRelays.delete(owner.sessionID)
      if (identity.id !== owner.sessionID) forgetBrokerSession(owner.sessionID)
    })
  }

  const renewRelayEpoch = (): void => {
    if (vars.shuttingDown || vars.relay === undefined) return
    vars.relay.delivery.beginEpoch()
    registrations.register().catch((error: unknown) => {
      if (vars.shuttingDown) return
      sessionStderr(
        `envoy-channel: could not register again after a reconnect (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
      )
    })
  }

  const takeDeliveryAnswer = (sessionID: string, asked: Relay, result: SubscribeResult): void => {
    if (sessionID !== identity.id || vars.relay !== asked) return
    asked.delivery.answered(result.delivery)
  }

  const followedTopics: ChannelTopics = createChannelTopics(() => vars.connection)

  function unfollowRemovedTopics(topics: readonly string[]): void {
    dropFromTopicsAndRegistry(topics).catch((error: unknown) => {
      sessionStderr(
        isBusUnanswered(error)
          ? `envoy-channel: the listener's message bus did not answer a request to drop a removed subscription from the registry — ${messageFor(error)}; the registry may already be without it, and the next heartbeat reconciles the registry and sets the consumer's filter to the topics it holds\n`
          : `envoy-channel: could not drop a removed subscription from the registry — ${messageFor(error)}; the next heartbeat reconciles it\n`,
      )
    })
  }

  function dropFromTopicsAndRegistry(
    topics: readonly string[],
    unregistered: readonly string[] = topics,
    exactShortKeys: readonly string[] = [],
  ): Promise<void> {
    if (topics.length > 0) followedTopics.unfollow(topics)
    if (topics.length > 0 && vars.relay?.sessionID === identity.id) {
      vars.relay.delivery.setFollowed(
        registrationTopics(vars.directSubject, followedTopics.topics(), heldRoles({ vars })),
      )
    }
    if (unregistered.length === 0 && exactShortKeys.length === 0) return Promise.resolve()
    const sessionID = identity.id
    return serialized(() => {
      if (exactShortKeys.length > 0 && identity.id !== sessionID) {
        throw new LoggableError("the session changed before unsubscribing")
      }
      return releaseAtListener(unregistered, exactShortKeys)
    })
  }

  async function releaseAtListener(
    topics: readonly string[],
    exactShortKeys: readonly string[] = [],
    settledShortKeys = exactShortKeys,
  ): Promise<void> {
    if (topics.length === 0 && exactShortKeys.length === 0) {
      if (settledShortKeys.length > 0) await ledger.released([], settledShortKeys)
      return
    }
    const observed = vars.shortRegistryKeys
    await options.client.unsubscribe({
      sessionID: identity.id,
      topics,
      ...(observed === undefined ? {} : { shortRegistryKeys: observed }),
      ...(exactShortKeys.length === 0 ? {} : { exactShortKeys }),
      clientInstanceID: options.clientInstanceID,
    })
    if (observed !== undefined) {
      for (const topic of expandSubscriptionTopics(topics)) observed.delete(topic)
      for (const key of exactShortKeys) observed.delete(normalizeSubscriptionTopic(key))
    }
    await ledger.released(topics, settledShortKeys)
  }

  const inboundOutage = inboundUnavailableWithTopics(
    (outage) => {
      const { line, told, wakes } = INBOUND_UNAVAILABLE_LINES[outage.kind]
      const retrying = registrations.retryingText(UNREACHED_RETRY_TEXT)
      sessionStderr(line(outage.why, retrying))
      const text = inboundUnavailableNoticeText(outage, retrying)
      const shown = wakes ? showNotice(text) : showStatus(text)
      shown.catch((noticeError: unknown) => {
        sessionStderr(
          `envoy-channel: the session could not be told ${told} — ${messageFor(noticeError)}\n`,
        )
      })
    },
    {
      restored: ({ kind }) => {
        const { line, told, wakes } = INBOUND_RESTORED_LINES[kind]
        sessionStderr(line)
        const text = inboundRestoredNoticeText(kind)
        const shown = wakes ? showNotice(text) : showStatus(text)
        shown.catch((noticeError: unknown) => {
          sessionStderr(
            `envoy-channel: the session could not be told ${told} — ${messageFor(noticeError)}\n`,
          )
        })
      },
      stopping: () => vars.shuttingDown,
    },
  )
  options.reportOutagesTo?.(inboundOutage)

  const registrations = registrationLane<SubscribeResult | undefined>({
    session: () => identity.id,
    register: (sent) => register(sent),
    serialize: serialized,
    schedule:
      options.scheduleRetry ??
      ((run, delayMs) => {
        const timer = setTimeout(run, delayMs)
        return () => {
          clearTimeout(timer)
        }
      }),
    extraTick: () => {
      void heartbeat(true)
    },
  })
  later.registrations = registrations

  const stampSessionTitle = sessionTitleStamp({ options, identity, sessionStderr })

  const register = async (sent: RegistrationSend): Promise<SubscribeResult | undefined> => {
    if (vars.shuttingDown) return
    if (vars.handoffDeliveryPending && vars.connectionLost === undefined) {
      await vars.followSession?.()
      if (vars.shuttingDown) return
      await restoreDelivery()
      vars.handoffDeliveryPending = false
      await withTimeout(
        vars.connection.flush(),
        options.handoffFlushTimeoutMs ?? HANDOFF_FLUSH_TIMEOUT_MS,
        "flushing NATS",
      ).catch((error: unknown) => {
        sessionStderr(
          `envoy-channel: could not confirm the relay subscription of ${identity.id} — ${natsFailureReason(error)}\n`,
        )
      })
      if (vars.shuttingDown) return
    }
    const title = sessionTitleOf({ options, identity })
    stampSessionTitle(title)
    const sessionID = identity.id
    const lost = vars.connectionLost
    const stopped = vars.relay?.stopped
    const relayMissing =
      lost !== undefined
        ? lostConnectionReason(lost)
        : stopped === undefined
          ? undefined
          : natsFailureReason(stopped.error)
    const asking =
      relayMissing === undefined && vars.relay?.sessionID === sessionID ? vars.relay : undefined
    return registerWithRelay({
      relay: asking?.delivery,
      ...(relayMissing === undefined ? {} : { relayMissing }),
      ownAgentSubject: vars.directSubject,
      followed: () => followedTopics.topics(),
      roles: heldRoles({ vars }),
      outage: inboundOutage,
      counts: sent.counts,
      send: (topics, deliveryRequest) =>
        options.client.subscribe({
          sessionID,
          directory: identity.directory,
          topics,
          port: 0,
          title,
          capabilities: options.capabilities(),
          driving: false,
          selfSubscribed: true,
          clientInstanceID: options.clientInstanceID,
          plugin: { name: options.pluginName, version: options.pluginVersion },
          delivery: deliveryRequest,
          fenced: sent.fenced,
        }),
      answered: (result) => {
        if (asking !== undefined) takeDeliveryAnswer(sessionID, asking, result)
      },
      drop: (topics, reason) => {
        if (identity.id !== sessionID) return
        for (const topic of topics) userTopics.delete(topic)
        followedTopics.unfollow(topics)
        ledger.followedChanged().catch((error: unknown) => {
          sessionStderr(
            `envoy-channel: the topics the listener refused stay in the delivery state until it is written next — ${messageFor(error)}\n`,
          )
        })
        showNotice(refusedTopicsNoticeText(topics, reason)).catch((noticeError: unknown) => {
          sessionStderr(
            `envoy-channel: the session could not be told which topics the listener refused — ${messageFor(noticeError)}\n`,
          )
        })
      },
      log: (line) => sessionStderr(`envoy-channel: ${line}\n`),
      stopping: () => vars.shuttingDown || sent.fenced(),
    })
  }

  return {
    closingRelays,
    subscribeRelay,
    resubscribeRelay,
    closeRelay,
    renewRelayEpoch,
    followedTopics,
    dropFromTopicsAndRegistry,
    releaseAtListener,
    inboundOutage,
    registrations,
  }
}

type RelayPart = ReturnType<typeof installRelay>

function installRoleRecord(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart,
  vars: ChannelSessionState,
) {
  const { identity, sessionStderr } = scope
  const writeRoleRecord = async (file: string, role: string): Promise<void> => {
    if (vars.shuttingDown) return
    await (options.writePersistedRole ?? writePersistedRole)(file, {
      session_id: identity.id,
      role,
      client_instance_id: options.clientInstanceID,
    })
  }

  const removeRoleRecord = async (file: string): Promise<void> => {
    if (vars.shuttingDown) return
    await rm(file, { force: true })
  }

  const restoreRole = async (previousSessionID: string): Promise<"settled" | "pending"> => {
    const previousFile = roleStateFile(options.stateDirectory, previousSessionID)
    const persisted = await readPersistedRole(previousFile)
    if (vars.shuttingDown) return "pending"
    if (persisted === undefined) return "settled"
    if (
      !mayActOnRoleRecord(
        persisted.client_instance_id,
        options.clientInstanceID,
        vars.heldRole !== undefined,
      )
    ) {
      return "settled"
    }
    const sessionID = identity.id
    const claim = await options.client.setRole({
      sessionID,
      role: persisted.role,
      soft: true,
      previousSessionID: persisted.session_id,
      clientInstanceID: options.clientInstanceID,
    })
    if (vars.shuttingDown) return "pending"
    if (!claim.claimed) {
      if (claim.holder === identity.id) return "pending"
      if (claim.holder !== persisted.session_id) await removeRoleRecord(previousFile)
      return "settled"
    }
    logRoleClaimWarnings(warnOnStderr, persisted.role, sessionID, claim.warnings)
    vars.heldRole = persisted.role
    const currentFile = roleStateFile(options.stateDirectory, identity.id)
    if (previousFile !== currentFile) await removeRoleRecord(previousFile)
    await writeRoleRecord(currentFile, persisted.role)
    return "settled"
  }

  const fireRegained = (role: string, reason: RoleRegainReason): void => {
    const hook = vars.regained
    if (hook === undefined) return
    void Promise.resolve()
      .then(() => hook(role, reason))
      .catch((error: unknown) => {
        sessionStderr(
          `envoy-channel: role ${role} regain hook failed (${reason}) — ${messageFor(error)}\n`,
        )
      })
  }

  let roleRefreshFailureReported = false
  const refreshRoleRecord = async (): Promise<void> => {
    if (vars.shuttingDown) return
    const roleFile = roleStateFile(options.stateDirectory, identity.id)
    try {
      await touchStateFile(roleFile)
      roleRefreshFailureReported = false
    } catch (error) {
      if (!roleRefreshFailureReported) {
        roleRefreshFailureReported = true
        sessionStderr(
          `envoy-channel: could not refresh the role record ${roleFile} (${messageFor(error)}); retrying every heartbeat\n`,
        )
      }
    }
  }

  const reassertRole = async (afterOutage: boolean): Promise<void> => {
    if (vars.heldRole === undefined) return
    const role = vars.heldRole
    const holding = await options.client.getRole(role).catch(undefinedOnNotFound)
    if (vars.shuttingDown) return
    if (roleHeldBy(holding, identity.id, options.clientInstanceID)) {
      await refreshRoleRecord()
      if (afterOutage && !vars.shuttingDown) fireRegained(role, "reregistered")
      return
    }
    const sessionID = identity.id
    const result = await options.client.setRole({
      sessionID,
      role,
      soft: true,
      clientInstanceID: options.clientInstanceID,
    })
    if (vars.shuttingDown) return
    if (!result.claimed) {
      if (result.holder !== identity.id) {
        vars.heldRole = undefined
        await removeRoleRecord(roleStateFile(options.stateDirectory, identity.id))
        return
      }
      await refreshRoleRecord()
      return
    }
    logRoleClaimWarnings(warnOnStderr, role, sessionID, result.warnings)
    fireRegained(role, "reclaimed")
  }

  const transferRole = async (): Promise<void> => {
    const from = vars.roleTransferFrom
    if (from === undefined) return
    try {
      vars.roleTransferFrom = (await restoreRole(from)) === "pending" ? from : undefined
      vars.roleTransferFailureReported = false
    } catch (error) {
      if (!vars.roleTransferFailureReported) {
        vars.roleTransferFailureReported = true
        sessionStderr(
          `envoy-channel: could not take back the role held by ${from} (${messageFor(error)}); retrying every heartbeat\n`,
        )
      }
    }
  }

  return { writeRoleRecord, restoreRole, reassertRole, transferRole }
}

type RoleRecordPart = ReturnType<typeof installRoleRecord>

interface HandoffReadContext {
  readonly handoffFile: string | undefined
}

function readHandoff(context: HandoffReadContext): Promise<string | undefined> | undefined {
  const { handoffFile } = context
  if (handoffFile === undefined) return undefined
  return readSessionHandoff(handoffFile)
}

interface RoleTransferContext {
  readonly vars: Pick<ChannelSessionState, "roleTransferFrom">
  readonly previous: string
}

function noteRoleTransfer(context: RoleTransferContext): void {
  const { vars, previous } = context
  vars.roleTransferFrom ??= previous
}

function installSessionAdoption(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart & TurnRestorePart & RelayPart,
  vars: ChannelSessionState,
) {
  const {
    identity,
    handoffFile,
    deregister,
    restoreTurns,
    closingRelays,
    closeRelay,
    followedTopics,
  } = scope
  const adoptHandoff = async (): Promise<string | undefined> => {
    const reading = readHandoff({ handoffFile })
    if (reading === undefined) return undefined
    const next = await reading
    if (next === undefined || next === identity.id) return undefined
    if (vars.connectionLost !== undefined) return undefined
    const previous = identity.id
    const previousSubject = vars.directSubject
    const nextSubject = legacyAgentSubject(next)
    followedTopics.follow(nextSubject)
    try {
      await withTimeout(
        vars.connection.flush(),
        options.handoffFlushTimeoutMs ?? HANDOFF_FLUSH_TIMEOUT_MS,
        "flushing NATS",
      )
      if (vars.shuttingDown) {
        followedTopics.unfollow([nextSubject])
        return undefined
      }
      await deregister(previous)
    } catch (error) {
      followedTopics.unfollow([nextSubject])
      throw error
    }
    if (vars.shuttingDown) {
      followedTopics.unfollow([nextSubject])
      return undefined
    }
    identity.set(next)
    vars.shortRegistryKeys = undefined
    options.adopted?.(previous, next)
    vars.directSubject = nextSubject
    closeRelay()
    if (!closingRelays.has(previous)) forgetBrokerSession(previous)
    vars.handoffDeliveryPending = true
    followedTopics.unfollow([previousSubject])
    await restoreTurns()
    noteRoleTransfer({ vars, previous })
    return previous
  }

  return { adoptHandoff }
}

interface StartRoleContext {
  readonly identity: Pick<SessionIdentity, "id">
  readonly vars: Pick<ChannelSessionState, "roleTransferFrom" | "roleTransferFailureReported">
  readonly restoreRole: RoleRecordPart["restoreRole"]
  readonly sessionStderr: (line: string) => void
}

async function restoreStartRole(context: StartRoleContext): Promise<void> {
  const { identity, vars, restoreRole, sessionStderr } = context
  try {
    vars.roleTransferFrom = (await restoreRole(identity.id)) === "pending" ? identity.id : undefined
  } catch (error) {
    if (error instanceof UnparseableRoleRecordError) {
      sessionStderr(`envoy-channel: ${messageFor(error)}; the session starts without a role\n`)
    } else {
      vars.roleTransferFrom = identity.id
      vars.roleTransferFailureReported = true
      sessionStderr(
        `envoy-channel: could not restore the role (${messageFor(error)}); the next heartbeat retries\n`,
      )
    }
  }
}

interface HandoffPruneContext {
  readonly options: Pick<DispatchSessionOptions, "stateDirectory">
}

function staleHandoffPrune(context: HandoffPruneContext): () => Promise<void> {
  const { options } = context
  return () => pruneStaleSessionHandoffs(options.stateDirectory)
}

interface DispatchPruneContext {
  readonly options: Pick<DispatchSessionOptions, "stateDirectory">
}

function staleDispatchPrunes(context: DispatchPruneContext): readonly (() => Promise<void>)[] {
  const { options } = context
  return [
    () => pruneStaleSessionTitles(options.stateDirectory),
    () => pruneStaleSessionTurns(options.stateDirectory),
  ]
}

interface RolePruneContext {
  readonly options: Pick<DispatchSessionOptions, "stateDirectory">
  readonly identity: Pick<SessionIdentity, "id">
}

function staleRolePrune(context: RolePruneContext): () => Promise<void> {
  const { options, identity } = context
  return () => pruneStaleSessionRoles(options.stateDirectory, identity.id)
}

interface HandoffWatchContext {
  readonly handoffFile: string | undefined
  readonly requestHeartbeat: () => void
}

function watchHandoffFile(context: HandoffWatchContext): () => void {
  const { handoffFile, requestHeartbeat } = context
  const handoffFileChanged = (current: Stats): void => {
    if (current.ino !== 0) requestHeartbeat()
  }
  if (handoffFile !== undefined) {
    watchFile(handoffFile, { interval: HANDOFF_POLL_MS }, handoffFileChanged)
    requestHeartbeat()
  }
  return () => {
    if (handoffFile !== undefined) unwatchFile(handoffFile, handoffFileChanged)
  }
}

interface RoleRegainContext {
  readonly vars: Pick<ChannelSessionState, "regained">
  readonly hook: RoleRegainHook
}

function rememberRegainHook(context: RoleRegainContext): void {
  const { vars, hook } = context
  vars.regained = hook
}

interface TurnEventContext extends TurnRoutingContext {
  readonly event: ModEvent
}

function observeTurnEvent(context: TurnEventContext): void {
  const { vars, event } = context
  vars.routing?.router.observe(event)
}

interface TurnRowContext extends TurnRoutingContext {
  readonly row: string
}

function turnMessageOf(context: TurnRowContext): string | undefined {
  const { vars, row } = context
  return vars.routing?.state.messageOf(row)
}

interface HeldRoleContext {
  readonly options: Pick<DispatchSessionOptions, "stateDirectory">
  readonly identity: Pick<SessionIdentity, "id">
  readonly vars: Pick<ChannelSessionState, "shuttingDown" | "heldRole">
  readonly writeRoleRecord: RoleRecordPart["writeRoleRecord"]
  readonly role: string
}

async function rememberHeldRole(context: HeldRoleContext): Promise<void> {
  const { options, identity, vars, writeRoleRecord, role } = context
  if (vars.shuttingDown) return
  vars.heldRole = role
  await writeRoleRecord(roleStateFile(options.stateDirectory, identity.id), role)
}

interface DispatchIdleContext {
  readonly routers: PersonTurnSetup["routers"]
  readonly landing: PersonTurnSetup["landing"]
}

function* dispatchIdles(context: DispatchIdleContext): Generator<Promise<void>> {
  const { routers, landing } = context
  for (const router of routers) yield router.idle()
  yield landing.idle()
}

export async function startChannelSession(options: DispatchSessionOptions): Promise<ChannelSession>
export async function startChannelSession<Host extends object, Mod>(
  options: DispatchSessionOptions & { readonly claudeStop?: Host },
  turnStopParts: ChannelTurnStopParts<Host, Mod>,
): Promise<ChannelSession>
export async function startChannelSession<Host extends object = never, Mod = never>(
  options: DispatchSessionOptions & { readonly claudeStop?: Host },
  turnStopParts?: ChannelTurnStopParts<Host, Mod>,
): Promise<ChannelSession> {
  const later = {} as ChannelSessionLater
  const channelSetupPart = installChannelSetup(options, later, turnStopParts)
  const { vars } = channelSetupPart
  const turnRestorePart = installTurnRestore(options, channelSetupPart, vars, later)
  const relayPart = installRelay(options, channelSetupPart, vars, later)
  const roleRecordPart = installRoleRecord(options, channelSetupPart, vars)
  const sessionAdoptionPart = installSessionAdoption(
    options,
    { ...channelSetupPart, ...turnRestorePart, ...relayPart },
    vars,
  )
  const {
    identity,
    lostConnections,
    watchedConnections,
    userTopics,
    sessionStderr,
    landing,
    routers,
    delivery,
    turnStopLifetime,
    turnStop,
    handoffFile,
    serialized,
    shutdownSettleMs,
    deregister,
    ledger,
    restoreDelivery,
    restoreTurns,
    rowSyncs,
    closingRelays,
    subscribeRelay,
    resubscribeRelay,
    closeRelay,
    renewRelayEpoch,
    followedTopics,
    dropFromTopicsAndRegistry,
    releaseAtListener,
    inboundOutage,
    registrations,
    writeRoleRecord,
    restoreRole,
    reassertRole,
    transferRole,
    adoptHandoff,
  } = {
    ...channelSetupPart,
    ...turnRestorePart,
    ...relayPart,
    ...roleRecordPart,
    ...sessionAdoptionPart,
  }
  let reopening = false
  let shutdownStarted = false
  let interestsRead = false

  const syncRegisteredInterests = async (): Promise<void> => {
    if (vars.shuttingDown) return
    const registry = await options.client.getInterest(identity.id).catch(undefinedOnNotFound)
    if (vars.shuttingDown) return
    const { topics, shortKeys } = registrySubscriptionTopics(registry?.topics)
    vars.shortRegistryKeys = shortKeys
    const state = ledger.state()
    const pendingShortKeys = state.unreleasedShortKeys
    const exactShortKeys = shortKeysForRetry(pendingShortKeys, shortKeys)
    const shortReleases =
      shortKeys === undefined ? [] : expandSubscriptionTopics([...shortKeys.keys()])
    if (!interestsRead) {
      const entry = expandSubscriptionTopics(topics)
      const released = releasedOnResume([...entry, ...shortReleases], state, userTopics)
      for (const topic of entry) {
        if (
          topic === vars.directSubject ||
          topic.startsWith(ROLE_TOPIC_PREFIX) ||
          released.includes(topic)
        ) {
          continue
        }
        userTopics.add(topic)
        followedTopics.follow(topic)
      }
      interestsRead = true
      try {
        await releaseAtListener(released, exactShortKeys, pendingShortKeys)
      } catch (error) {
        process.stderr.write(
          `envoy-channel: could not release the topics this session unfollowed (${messageFor(error)}); the next heartbeat releases them\n`,
        )
      }
      return
    }
    const followed = new Set(followedTopics.topics())
    const drifted = topics.filter(
      (topic) =>
        topic !== vars.directSubject &&
        !topic.startsWith(ROLE_TOPIC_PREFIX) &&
        !followed.has(topic),
    )
    const released = releasedOnResume(shortReleases, state, userTopics)
    await releaseAtListener([...drifted, ...released], exactShortKeys, pendingShortKeys)
  }

  let heartbeatInFlight = false
  let heartbeatRequested = false
  let outageReported = false
  const heartbeat = async (fromRetry = false): Promise<void> => {
    if (vars.shuttingDown) return
    void vars.routing?.router.recover()
    reopenConnection()
    if (heartbeatInFlight) return
    heartbeatInFlight = true
    const settleHeartbeat = registrations.heartbeatBegan()
    let registrationReachedNothing = false
    try {
      const handedOffFrom = await serialized(async () => {
        if (vars.shuttingDown) return undefined
        const previous = await adoptHandoff()
        await resubscribeRelay()
        return previous
      })
      try {
        await registrations.register()
      } catch (error) {
        vars.registrationFailed = true
        registrationReachedNothing = error instanceof EnvoyUnreachedError
        throw error
      }
      await serialized(async () => {
        if (vars.shuttingDown) return
        if (handedOffFrom !== undefined) {
          await transferRole()
          sessionStderr(
            `envoy: session id changed ${handedOffFrom} -> ${identity.id}; re-registered\n`,
          )
        }
        if (vars.shuttingDown) return
        await reassertRole(vars.registrationFailed)
        if (vars.shuttingDown) return
        await transferRole()
        await syncRegisteredInterests()
      })
      vars.registrationFailed = false
      outageReported = false
      settleHeartbeat()
    } catch (error) {
      if (vars.shuttingDown) return
      if (!fromRetry) registrations.heartbeatFailed(registrationReachedNothing)
      if (outageReported) return
      outageReported = true
      sessionStderr(
        `envoy-channel: registry heartbeat failed (${messageFor(error)}); ${registrations.retryingText("retrying at the next heartbeat")}\n`,
      )
    } finally {
      heartbeatInFlight = false
      if (heartbeatRequested) {
        heartbeatRequested = false
        void heartbeat()
      }
    }
  }
  later.heartbeat = heartbeat
  const requestHeartbeat = (): void => {
    if (heartbeatInFlight) heartbeatRequested = true
    else void heartbeat()
  }

  await restoreTurns()
  const remembered = await restoreDelivery()
  followedTopics.follow(vars.directSubject)
  for (const topic of expandSubscriptionTopics(remembered)) {
    userTopics.add(topic)
    followedTopics.follow(topic)
  }
  await syncRegisteredInterests().catch((error: unknown) => {
    sessionStderr(
      `envoy-channel: could not read the registered interests (${messageFor(error)}); the next heartbeat retries\n`,
    )
  })
  const closedBeforeFlush = await flushThroughRedials(vars.connection, options.startSignal)
  if (closedBeforeFlush !== undefined) {
    if (options.reopen === undefined) throw closedStart(closedBeforeFlush)
    const closeError = await closeErrorOf(vars.connection)
    if (options.startSignal?.aborted === true) throw new Error(START_STOPPING)
    connectionClosed(vars.connection, closeError ?? closedBeforeFlush.error)
  }
  await registrations.register().catch((error: unknown) => {
    vars.registrationFailed = true
    sessionStderr(
      `envoy-channel: the first registration failed (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
    )
  })
  await serialized(() => restoreStartRole({ identity, vars, restoreRole, sessionStderr }))
  for (const prune of [
    staleHandoffPrune({ options }),
    ...staleDispatchPrunes({ options }),
    staleRolePrune({ options, identity }),
  ]) {
    if (vars.shuttingDown) break
    await prune().catch((error: unknown) => {
      sessionStderr(`envoy-channel: could not prune stale session state (${messageFor(error)})\n`)
    })
  }
  const heartbeatTimer = setInterval(() => {
    void heartbeat()
  }, options.heartbeatMs)
  const unwatchHandoffFile = watchHandoffFile({ handoffFile, requestHeartbeat })
  function connectionClosed(closed: ChannelConnection, closeError: unknown): void {
    if (vars.shuttingDown || closed !== vars.connection || lostConnections.has(closed)) return
    lostConnections.add(closed)
    vars.connectionLost = { closeError, dialError: undefined }
    if (vars.relay !== undefined) vars.relay.subscription = undefined
    sessionStderr(
      `envoy-channel: the NATS connection closed for good (${lostConnectionReason(vars.connectionLost)}); ${options.reopen === undefined ? "nothing dials a new one" : "dialing a new one"}\n`,
    )
    registrations.register().catch(() => {
      vars.registrationFailed = true
    })
    reopenConnection()
  }

  function reopenConnection(): void {
    const lost = vars.connectionLost
    const reopen = options.reopen
    if (lost === undefined || reopen === undefined || reopening || vars.shuttingDown) return
    reopening = true
    void reopenFor(lost, reopen).finally(() => {
      reopening = false
      if (vars.connectionLost !== undefined && vars.connectionLost !== lost) reopenConnection()
    })
  }

  async function reopenFor(lost: LostConnection, reopen: ReopenConnection): Promise<void> {
    let reopened: ReopenedConnection
    try {
      reopened = await reopen((dialError) => {
        lost.dialError = dialError
      })
    } catch (error) {
      if (vars.shuttingDown) return
      lost.dialError = error
      sessionStderr(
        `envoy-channel: gave up opening a new NATS connection (${natsFailureReason(error)}); dialing again at the next heartbeat\n`,
      )
      return
    }
    const live = reopened.connection
    if (vars.shuttingDown) {
      void live.close().catch(() => undefined)
      return
    }
    vars.connection = live
    vars.followSession = reopened.followSession
    reopened.reportOutagesTo?.(inboundOutage)
    if (vars.relay !== undefined && !vars.handoffDeliveryPending) subscribeRelay(vars.relay)
    watchConnection(live)
    const reconnected = await serialized(async () => {
      await withTimeout(
        live.flush(),
        options.handoffFlushTimeoutMs ?? HANDOFF_FLUSH_TIMEOUT_MS,
        "flushing NATS",
      ).catch((error: unknown) => {
        sessionStderr(
          `envoy-channel: could not confirm the relay subscription on the new NATS connection — ${natsFailureReason(error)}\n`,
        )
      })
      if (vars.shuttingDown || live !== vars.connection || live.isClosed()) return false
      vars.connectionLost = undefined
      vars.relay?.delivery.beginEpoch()
      return true
    })
    if (!reconnected) return
    await registrations.register().catch((error: unknown) => {
      vars.registrationFailed = true
      sessionStderr(
        `envoy-channel: could not register on the new NATS connection (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
      )
    })
  }

  function watchConnection(watched: ChannelConnection): void {
    if (watchedConnections.has(watched)) return
    watchedConnections.add(watched)
    void (async () => {
      try {
        for await (const status of watched.status()) {
          if (status.type !== "reconnect") continue
          renewRelayEpoch()
        }
      } catch (error) {
        sessionStderr(
          `envoy-channel: the NATS connection's status reader failed — ${natsFailureReason(error)}\n`,
        )
      }
    })()
    void watched.closed().then(
      (closeError) => connectionClosed(watched, closeError),
      (closeError: unknown) => connectionClosed(watched, closeError),
    )
  }
  watchConnection(vars.connection)

  return {
    delivery,
    ...(turnStop === undefined ? {} : { turnStop }),
    topics: () => followedTopics.topics(),
    async follow(topics) {
      if (vars.shuttingDown) return { added: [], warnings: [] }
      const fresh: string[] = []
      for (const topic of expandSubscriptionTopics(topics)) {
        if (topic === vars.directSubject || userTopics.has(topic)) continue
        userTopics.add(topic)
        followedTopics.follow(topic)
        fresh.push(topic)
      }
      let warnings: readonly string[] = []
      let registrationError: string | undefined
      try {
        if (!vars.connection.isClosed()) await vars.connection.flush()
        const answer = await registrations.register()
        if (answer !== undefined) warnings = warningsForNamedTopics(answer, topics)
      } catch (error) {
        registrationError = messageFor(error)
      }
      if (fresh.length > 0) {
        await ledger.followedChanged()
      }
      return registrationError === undefined
        ? { added: fresh, warnings }
        : { added: fresh, warnings, registrationError }
    },
    async unfollow(topics) {
      if (vars.shuttingDown) return { removed: [] }
      const requested = topics === undefined ? [...userTopics] : expandSubscriptionTopics(topics)
      const removed = requested.filter((topic) => userTopics.delete(topic))
      const registryOnly = namedShortRegistryRemovals(
        topics === undefined ? undefined : requested,
        removed,
        vars.shortRegistryKeys,
      )
      if (removed.length === 0 && registryOnly === undefined) return { removed }
      const unregistered = removed.filter((topic) => !topic.startsWith(ROLE_TOPIC_PREFIX))
      const exactShortKeys = registryOnly === undefined ? [] : [...registryOnly.values()]
      const unsubscribing = dropFromTopicsAndRegistry(removed, unregistered, exactShortKeys).then(
        () => undefined,
        messageFor,
      )
      await ledger.followedChanged(unregistered, exactShortKeys)
      const registrationError = await unsubscribing
      if (registrationError !== undefined) return { removed, registrationError }
      return {
        removed: registryOnly === undefined ? removed : [...removed, ...registryOnly.keys()],
      }
    },
    onRoleRegained(hook) {
      rememberRegainHook({ vars, hook })
    },
    capabilitiesChanged() {
      if (vars.shuttingDown) return
      registrations.register().catch((error: unknown) => {
        if (vars.shuttingDown) return
        sessionStderr(
          `envoy-channel: could not advertise this session's delivery modes (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
        )
      })
    },
    observe(event) {
      observeTurnEvent({ vars, event })
    },
    messageOf(row) {
      return turnMessageOf({ vars, row })
    },
    heldRow(row) {
      return vars.routing?.router.heldRow?.(row)
    },
    async rememberRole(role) {
      await serialized(() => rememberHeldRole({ options, identity, vars, writeRoleRecord, role }))
    },
    stopping() {
      return vars.shuttingDown
    },
    async shutdown(retainRegistration) {
      if (shutdownStarted) return
      shutdownStarted = true
      vars.shuttingDown = true
      turnStopLifetime?.abort()
      clearInterval(heartbeatTimer)
      registrations.stop()
      unwatchHandoffFile()
      closeRelay()
      const settleBy = Date.now() + shutdownSettleMs
      const deregistered = settledWithin(vars.registryWrites, shutdownSettleMs)
        .then(async () => {
          const retain = await retainRegistration?.().catch((error: unknown) => {
            process.stderr.write(
              `envoy-channel: could not check the session handoff — ${messageFor(error)}\n`,
            )
            return false
          })
          if (!retain) {
            await deregister(
              identity.id,
              Math.max(0, settleBy - Date.now()),
              LISTENER_CALL_TIMEOUT_MS,
            )
          }
        })
        .then(
          () => undefined,
          (error: unknown) => ({ error }),
        )
      await settledWithin(
        Promise.all(Array.from(closingRelays.values(), ({ closed }) => closed)),
        Math.max(0, settleBy - Date.now()),
      )
      await followedTopics.close()
      const failure = await deregistered
      if (failure !== undefined) {
        process.stderr.write(
          `envoy-channel: session deregistration failed — ${messageFor(failure.error)}\n`,
        )
      }
      await vars.stateWriter?.idle()
      for (const idle of dispatchIdles({ routers, landing })) await idle
      await Promise.all(
        Array.from(rowSyncs, (sync) =>
          sync.close().catch((error: unknown) => {
            process.stderr.write(
              `envoy-channel: could not close the transcript's sync handle — ${messageFor(error)}\n`,
            )
          }),
        ),
      )
    },
  }
}

export interface ChannelToolRuntime {
  readonly identity: SessionIdentity
  readonly client: EnvoyClient
  readonly session: ChannelSession
  readonly clientInstanceID: string
}
export async function executeEnvoyTool(
  runtime: ChannelToolRuntime,
  name: string,
  input: unknown,
): Promise<unknown> {
  const { identity } = runtime
  const spec = envoyToolSpecs.find((candidate) => candidate.name === name)
  if (spec === undefined) throw new UnsupportedEnvoyToolError(name)
  switch (spec.operation) {
    case EnvoyToolOperation.send: {
      const args = parseArguments(spec, input)
      const result = await runtime.client.send({
        source: "agent",
        sourceSessionID: identity.id,
        targetSessionID: args.session_id,
        message: args.message,
        ...(args.idempotency_key === undefined ? {} : { idempotencyKey: args.idempotency_key }),
        ...toMessageMetadata(args),
      })
      if (result.keyTaken !== undefined) {
        return { message: keyTakenText(result, "envoy_send"), ...keyTakenDetails(result) }
      }
      return {
        message: sendConfirmationText(result),
        event_id: result.envelope.event_id,
        recipient: result.recipient,
        recipient_state: result.recipientState,
        confirmed: result.confirmed,
        state: result.state,
        ...(result.lastSeen === undefined ? {} : { last_seen: result.lastSeen }),
      }
    }
    case EnvoyToolOperation.publish: {
      const args = parseArguments(spec, input)
      const result = await runtime.client.publish({
        source: "agent",
        sourceSessionID: identity.id,
        topic: args.topic,
        message: args.message,
        ...toMessageMetadata(args),
      })
      if (result.keyTaken !== undefined) {
        return { message: keyTakenText(result, "envoy_publish"), ...keyTakenDetails(result) }
      }
      return {
        message: publishConfirmationText(result, { senderNamed: true }),
        event_id: result.envelope.event_id,
        topic: result.envelope.topic,
        ...publishResultDetails(result),
      }
    }
    case EnvoyToolOperation.subscribe: {
      const args = parseArguments(spec, input)
      const { added, warnings, registrationError } = await runtime.session.follow(args.topics)
      if (registrationError !== undefined) return { added, registrationError }
      const interest = await runtime.client.getInterest(identity.id)
      return warnings.length === 0 ? interest : { ...interest, warnings }
    }
    case EnvoyToolOperation.unsubscribe: {
      const args = parseArguments(spec, input)
      const { removed, registrationError } = await runtime.session.unfollow(args.topics)
      return {
        removed,
        kept: [],
        ...(registrationError === undefined ? {} : { registrationError }),
      }
    }
    case EnvoyToolOperation.listInterests: {
      parseArguments(spec, input)
      const registry = await runtime.client.getInterest(identity.id)
      const interests = mergeInterestSources(registry.topics, runtime.session.topics())
      return {
        ...registry,
        topics: [...interests.keys()],
        interests: [...interests].map(([topic, source]) => ({ topic, source })),
      }
    }
    case EnvoyToolOperation.whoami:
      parseArguments(spec, input)
      return { session_id: identity.id, machine_id: machineID(), dir: identity.directory }
    case EnvoyToolOperation.listSessions: {
      const args = parseArguments(spec, input)
      const sessions = await runtime.client.listSessions({
        ...(args.dir === undefined ? {} : { directory: args.dir }),
        ...(args.title === undefined ? {} : { title: args.title }),
        include: "unresponsive",
      })
      return sessionsOnMachine(sessions, args.machine)
    }
    case EnvoyToolOperation.setRole: {
      const args = parseArguments(spec, input)
      refuseClaimWhileStopping(runtime.session, args.role)
      const sessionID = identity.id
      const result = await runtime.client.setRole({
        sessionID,
        role: args.role,
        clientInstanceID: runtime.clientInstanceID,
      })
      refuseClaimWhileStopping(runtime.session, args.role)
      if (!result.claimed) throw new Error(`role ${args.role} is held by ${result.holder}`)
      logRoleClaimWarnings(warnOnStderr, args.role, sessionID, result.warnings)
      await runtime.session.rememberRole(args.role)
      return result.warnings.length === 0
        ? result.interest
        : { ...result.interest, warnings: result.warnings }
    }
    case EnvoyToolOperation.getRole: {
      const args = parseArguments(spec, input)
      const role = await runtime.client.getRole(args.role)
      return { ...role, holder_state: holderStateOf(role) }
    }
    case EnvoyToolOperation.inbox:
      parseArguments(spec, input)
      return runtime.session.delivery.inbox()
    case EnvoyToolOperation.slackPost: {
      const args = parseArguments(spec, input)
      const posted = await postSlackReply({
        channel: args.channel,
        threadTs: args.thread_ts,
        text: args.text,
      })
      return { channel: posted.channel, thread_ts: posted.threadTs, ts: posted.ts }
    }
  }
}

function refuseClaimWhileStopping(session: ChannelSession, role: string): void {
  if (session.stopping()) throw new RoleClaimStoppingError(role)
}

function pluginStateDirectory(): string {
  const pluginData = pluginDataDirectory(process.env, "claude")
  if (pluginData === undefined) {
    throw new Error(
      "CLAUDE_PLUGIN_DATA is required to preserve an Envoy role across channel server restarts",
    )
  }
  return pluginData
}

export interface NativeTranscript {
  readonly configDir: string
  readonly sessionId: string
}

export function claudeNativeTranscript(
  env: Readonly<Record<string, string | undefined>>,
  modSessionId: () => string | undefined,
): (sessionId: string) => NativeTranscript | undefined {
  const followsClear = configuredValue(env["ENVOY_SESSION_ID"]) === undefined
  return (sessionId) => {
    const native = followsClear
      ? sessionId
      : (modSessionId() ?? configuredValue(env["CLAUDE_CODE_SESSION_ID"]))
    if (native === undefined) return undefined
    return {
      configDir: configuredValue(env["CLAUDE_CONFIG_DIR"]) ?? join(homedir(), ".claude"),
      sessionId: native,
    }
  }
}

export function restoredNativeUserRows(
  transcript: (sessionId: string) => NativeTranscript | undefined,
): (sessionId: string) => Promise<ReadonlySet<string>> {
  const firstRead = new Map<string, string>()
  return async (sessionId) => {
    const found = transcript(sessionId)
    if (found === undefined) {
      throw new Error("Claude Code has named no native session id for this session")
    }
    const first = firstRead.get(sessionId)
    if (first === undefined) firstRead.set(sessionId, found.sessionId)
    else if (found.sessionId !== first) {
      throw new Error(
        `Claude Code now names native session ${found.sessionId}, and this session's restore reads the transcript of native session ${first} alone`,
      )
    }
    return await readClaudeNativeUserRows(found.configDir, found.sessionId)
  }
}

export function phaseHookInbox(
  inbox: ChannelNotifier,
): (text: string, carried?: string) => Promise<void> {
  return async (text, carried) => {
    await untilTaken(
      (await inbox.notification({
        content: text,
        ...(carried === undefined ? {} : { carried }),
      })) ?? undefined,
    )
  }
}

export async function runEnvoyChannelServer(): Promise<void> {
  const directory = projectDirectory()
  const pane = await legionPane(process.env)
  let stopping = false
  const serverStderr = gatedStderr(() => stopping)
  const logLegionLine = (line: string): void => {
    if (!stopping) logLegion(line)
  }
  const paneServer = { stopping: () => stopping, log: logLegionLine }
  const configFile = sessionConfigFile("claude", process.env)
  const currentSessionId = (): string => identity.id
  const { dispatch, envoy, notice } = await sessionSettings(configFile, process.env, {
    cwd: directory,
    session: currentSessionId,
  })
  if (notice !== null) serverStderr(`envoy-channel: ${notice}\n`)
  const overrideSessionId = process.env["ENVOY_SESSION_ID"]
  const pluginData = pluginDataDirectory(process.env, "claude")
  const title = await sessionTitle(
    {
      ENVOY_SESSION_TITLE: process.env["ENVOY_SESSION_TITLE"],
      TMUX: process.env["TMUX"],
      TMUX_PANE: process.env["TMUX_PANE"],
    },
    directory,
    {
      chosen: (sessionId) =>
        pluginData === undefined
          ? undefined
          : readChosenTitleSync(sessionTitleFile(pluginData, sessionId)),
    },
  )
  const stampTitle = (sessionId: string, value: string): void => {
    writeSessionTitle(dispatchSessionDirectory(process.env, sessionId), value)
  }

  const stamping = dispatch.enabled && configuredValue(overrideSessionId) === undefined
  const stampOnce = (resolveId: () => string): void => {
    if (!stamping) return
    try {
      const sessionId = resolveId()
      const own = title(sessionId)
      if (own !== "") stampTitle(sessionId, own)
    } catch (error) {
      serverStderr(
        `envoy-channel: could not write the session title for the dispatch command — ${messageFor(error)}; the dispatch command's writes carry no session title\n`,
      )
    }
  }
  if (!envoy.enabled) {
    stampOnce(() =>
      claudeSessionId({
        ENVOY_SESSION_ID: overrideSessionId,
        CLAUDE_CODE_SESSION_ID: process.env["CLAUDE_CODE_SESSION_ID"],
      }),
    )
    const refusal = `Envoy is off for this session: ${envoy.error ?? envoy.notice}`
    if (pane !== undefined) {
      stopPane(`a Legion pane needs Envoy for its task; ${refusal}`, paneServer)
    }
    await serveEnvoyOff(MCP_SERVER_INFO, refusal)
    return
  }
  const identity = new SessionIdentity(
    claudeSessionId({
      ENVOY_SESSION_ID: overrideSessionId,
      CLAUDE_CODE_SESSION_ID: process.env["CLAUDE_CODE_SESSION_ID"],
    }),
    directory,
  )
  const stateDirectory = pluginStateDirectory()
  const booting = new AbortController()
  const inboxSocket = configuredValue(process.env[INBOX_VARIABLE])
  const stopSocket = process.env[INBOX_STOP_VARIABLE]
  const bundlePath = process.argv[1] ?? ""
  const inbox =
    inboxSocket === undefined
      ? undefined
      : createInboxNotifier(
          inboxSocket,
          process.env[INBOX_ATTEMPT_ROWS_VARIABLE],
          process.env[INBOX_RECEIPTS_VARIABLE],
          {
            signal: booting.signal,
            waiting: process.env[INBOX_WAITING_VARIABLE],
            log: (text) => serverStderr(`envoy-channel: ${text}\n`),
          },
        )
  const claudeRuntimeId = claudeSessionId({
    CLAUDE_CODE_SESSION_ID: process.env["CLAUDE_CODE_SESSION_ID"],
  })
  const paneCards = inbox === undefined ? undefined : trackPaneCards(inbox, claudeRuntimeId)

  const server = new Server(MCP_SERVER_INFO, {
    capabilities: { tools: {} },
    instructions: CHANNEL_INSTRUCTIONS,
  })
  const client = createEnvoyClient({
    baseUrl: envoy.url,
    fetch: globalThis.fetch,
    credential: envoy.credential,
    noCredential: envoy.noCredential,
    withoutCredential: withoutCredentialOncePerSession(warnOnStderr, () => identity.id),
    stopping: () => stopping,
  })
  const clientInstanceID = newClientInstanceID()
  let runtime: ChannelToolRuntime | undefined
  let starting = "it reads its settings"
  let claim: LegionClaim | undefined
  const daemon = pane === undefined ? undefined : paneDaemonClient(pane.daemonUrl)
  const phaseLog = paneReminderLog(logLegionLine)
  const claimBooted = Promise.withResolvers<void>()
  let reportFirstTurn: (() => void) | undefined
  const sessionStateDirectory = (): string => dispatchSessionDirectory(process.env, identity.id)
  const phaseHook =
    pane === undefined || daemon === undefined
      ? undefined
      : createPhaseHookEndpoint({
          stateFile: phaseStallFile(pane.configDir, identity.id),
          claim: () => claim?.capability(),
          booted: claimBooted.promise,
          firstTurnStarted: () => reportFirstTurn?.(),
          sessionStateDirectory,
          readOwed: (input, signal) => daemon.owed(input, { signal }),
          readTask: (input, signal) => daemon.task(input, { signal }),
          reportNews: (input, signal) => daemon.waitNews(input, { signal }),
          reportActivity: (input, signal) => daemon.activity(input, { signal }),
          inbox: inbox === undefined ? undefined : phaseHookInbox(inbox),
          publish: client.publish,
          env: process.env,
          log: phaseLog,
        })
  const toolDefinitions = [
    ...channelToolDefinitions(),
    ...(daemon === undefined ? [] : [legionToolDefinition(), phaseHookToolDefinition()]),
  ]
  server.setRequestHandler(ListToolsRequestSchema, async () => ({ tools: toolDefinitions }))
  server.setRequestHandler(CallToolRequestSchema, async (request, extra) => {
    if (phaseHook !== undefined && request.params.name === PHASE_HOOK_TOOL_NAME) {
      return mcpResult(await phaseHook.handle(request.params.arguments, extra.signal))
    }
    if (daemon !== undefined && request.params.name === LEGION_TOOL_NAME) {
      const legionRuntime: LegionToolRuntime = {
        daemon,
        claim: () => claim?.capability(),
        env: process.env,
        handoffReport: paneHandoffReport(process.env),
        branchHead: (step) => findPushedBranchHead({ env: process.env, step }),
      }
      const answer = await answerLegionTool(
        legionRuntime,
        request.params.arguments ?? {},
        {
          updateAnswered: () => phaseHook?.updateAnswered(),
          waitDeclared: (id) => phaseHook?.waitDeclared(id),
          sessionStateDirectory,
          warn: logLegionLine,
        },
        extra.signal,
      )
      return mcpResult(answer)
    }
    if (runtime === undefined)
      throw new Error(`Envoy channel server is still starting: ${starting}`)
    try {
      return mcpResult(
        await executeEnvoyTool(runtime, request.params.name, request.params.arguments),
      )
    } catch (error) {
      if (error instanceof UnsupportedEnvoyToolError) throw error
      return { content: [{ type: "text", text: messageFor(error) }], isError: true }
    }
  })
  let modLink: ModLink | undefined
  const linked = Promise.withResolvers<ModLink>()
  const nativeTranscript = claudeNativeTranscript(process.env, () => modLink?.sessionId())
  let agentStream: AgentStreamRunner | undefined
  const paneInput =
    inboxSocket === undefined
      ? tmuxPaneInput({ TMUX: process.env["TMUX"], TMUX_PANE: process.env["TMUX_PANE"] })
      : undefined
  const claude: ModSession = modSession({
    ...(paneInput === undefined ? {} : { pane: paneInput }),
    link: {
      request: (call, args, requestOptions) => {
        const link = modLink
        if (link === undefined) {
          return Promise.reject(new Error("this session has no link to Claude Code"))
        }
        return link.request(call, args, requestOptions)
      },
      connected: () => modLink?.connected() === true,
    },
    warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
  })
  const notifier = claudeNotifier(claude, paneCards)
  const capabilities = (): readonly DeliveryCapability[] =>
    sessionCapabilities({ pane: inboxSocket !== undefined, mod: modLink?.connected() === true })

  const stopped = Promise.withResolvers<void>()
  let session: ChannelSession | undefined
  let stopNatsKeeper = (): void => {}
  const stop = (): void => {
    if (stopping) return
    stopping = true
    booting.abort()
    stopNatsKeeper()
    phaseHook?.stop()
    void modLink?.close().catch(() => undefined)
    if (agentStream === undefined) paneCards?.move(undefined)
    else agentStream.stop()
    if (session === undefined) {
      stopped.resolve()
      return
    }
    void session.shutdown().finally(stopped.resolve)
  }
  process.stdin.once("end", stop)
  process.once("SIGTERM", stop)
  process.once("SIGINT", stop)
  process.once("SIGHUP", stop)
  await server.connect(new StdioServerTransport())
  const linking = startModLink({
    sessionId: claudeRuntimeId,
    env: process.env,
    warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
  }).then(
    (link) => {
      modLink = link
      if (stopping) void link.close().catch(() => undefined)
      else linked.resolve(link)
    },
    (error: unknown) => {
      serverStderr(
        `envoy-channel: no link to this session's Claude Code mod — ${messageFor(error)}; the session runs on without one\n`,
      )
    },
  )

  const commandWaitingMs = shorterInterval(
    process.env,
    COMMAND_WAITING_VARIABLE,
    COMMAND_WAITING_MS,
    (text) => serverStderr(`envoy-channel: ${text}\n`),
  )

  const router = (
    state: UserTurnState,
    reply: UserTurnRouterOptions["reply"],
    taken: UserTurnRouterOptions["taken"],
    tell: TellSession,
    stopsSettled: NonNullable<UserTurnRouterOptions["stopsSettled"]>,
  ): UserTurnRouter => {
    const say = (text: string): void => serverStderr(`envoy-channel: ${text}\n`)
    const options: ClaudeUserTurnRouterOptions = {
      commandWaitingMs,
      dispatch: (ms) => userTurnDispatchClient(identity, configFile, ms),
      effortPicked: (effort) => agentStream?.pickedEffort(effort),
      refreshSettings: () => agentStream?.refresh(),
      reply,
      session: claude,
      sessionId: () => identity.id,
      signal: booting.signal,
      state,
      stopsSettled,
      taken,
      tell,
      warn: say,
      log: say,
      nativeSends: async () => {
        const transcript = nativeTranscript(identity.id)
        if (transcript === undefined) {
          throw new Error("Claude Code has named no native session id for this session")
        }
        return await readClaudeNativeSendTexts(transcript.configDir, transcript.sessionId)
      },
      ...(inbox === undefined
        ? {}
        : {
            inbox: {
              ...inbox,
              notification: (input) => {
                void phaseHook?.news()
                return inbox.notification(input)
              },
            },
          }),
    }
    return createUserTurnRouter(options)
  }

  let connection: ChannelConnection | undefined
  try {
    const { inbound } = envoy
    if ("off" in inbound) {
      if (pane !== undefined) {
        stopPane(
          `a Legion pane's task reaches it over NATS, and inbound messages are off: ${inbound.off}`,
          paneServer,
        )
      }
      stampOnce(() => identity.id)
      session = inboundOffChannelSession({
        identity,
        stateDirectory,
        why: inbound.off,
        stopping: () => stopping,
      })
    } else {
      starting =
        "relaySetting" in inbound
          ? "it opens the listener's relay socket for this session, and its stderr says why an open failed"
          : inbound.natsCredential.kind === "broker"
            ? "it waits for this session's broker token, and its stderr says what each trade came to"
            : "it connects to NATS"
      const natsName = channelConnectionName(
        `claude-envoy-channel-${identity.id}`,
        bundlePath,
        packageName,
      )
      const dialled = await dialChannelInbound(
        inbound,
        envoy.url,
        currentSessionId,
        natsName,
        (text, dialError) => {
          if (dialError !== undefined) starting = text
          serverStderr(`envoy-channel: ${text}\n`)
        },
        connect,
        booting.signal,
        () => stopping,
      ).catch((error: unknown) => {
        if (stopping) return undefined
        throw error
      })
      if (dialled === undefined) return
      connection = dialled.connection
      stopNatsKeeper = dialled.stop
      starting = "it registers this session with Envoy"
      const admission =
        dialled.followSession === undefined ? undefined : sessionAdmission(identity.id)
      const admitting = admittingMoves(admission, identity)
      const followSession = admitting(dialled.followSession)
      const reopen = channelReopener({
        inbound,
        listenerUrl: envoy.url,
        session: currentSessionId,
        name: natsName,
        signal: booting.signal,
        stopping: () => stopping,
        warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
        swapKeeper: (stop) => {
          stopNatsKeeper()
          stopNatsKeeper = stop
        },
        admitting,
        useConnection: (next) => {
          connection = next
          agentStream?.useConnection(next)
        },
      })
      const started = await startChannelSession(
        {
          identity,
          connection,
          notifier,
          claudeStop: {
            inboxSocket,
            stopSocket,
            ...(paneInput === undefined ? {} : { tmux: { pane: paneInput, mod: claude } }),
            ...(phaseHook === undefined ? {} : { bridgeSettled: phaseHook.bridgeStopSettled }),
          },
          capabilities,
          router,
          receiptBridge: inbox?.receipts !== undefined,
          ...(inbox === undefined
            ? {}
            : { nativeUserRows: restoredNativeUserRows(nativeTranscript) }),
          nativeRowSync: (sessionId) =>
            claudeTranscriptRowSync(async () => {
              const found = nativeTranscript(sessionId)
              return found === undefined
                ? undefined
                : await findClaudeTranscript(found.configDir, found.sessionId, true)
            }),
          ...(phaseHook === undefined
            ? {}
            : {
                deliveryWritten: (key: string | undefined) => void phaseHook.news(key),
              }),
          client,
          heartbeatMs: envoy.heartbeatMs,
          configFile,
          dispatch: (ms) => userTurnDispatchClient(identity, configFile, ms),
          stateDirectory,
          clientInstanceID,
          title,
          pluginVersion: installedPluginVersion(bundlePath) ?? "source",
          pluginName: packageName,
          ...(stamping ? { stampTitle } : {}),
          ...(configuredValue(overrideSessionId) === undefined ? { handoffPid: process.ppid } : {}),
          ...(followSession === undefined ? {} : { followSession }),
          ...(dialled.reportOutagesTo === undefined
            ? {}
            : { reportOutagesTo: dialled.reportOutagesTo }),
          adopted: (previous, next) => {
            if (agentStream === undefined) paneCards?.move(next)
            else agentStream.sessionAdopted(previous, next)
          },
          reopen,
          startSignal: booting.signal,
        },
        claudeTurnStopParts,
      ).catch((error: unknown) => {
        if (stopping) return undefined
        throw error
      })
      if (started === undefined) return
      session = started
      const live = session
      void linked.promise.then((link) => {
        if (stopping || connection === undefined) return
        const followsSessionId = configuredValue(overrideSessionId) === undefined
        agentStream = startAgentStream({
          connection,
          liveView: dialled.liveView,
          warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
          followsSessionId,
          ...(admission === undefined ? {} : { admitted: (id: string) => admission.admitted(id) }),
          isPane: inbox !== undefined,
          ...(paneCards === undefined ? {} : { paneCards }),
          link,
          sessionId: identity.id,
          ...(live.turnStop === undefined ? {} : { turnStop: live.turnStop }),
          transcript: {
            configDir:
              configuredValue(process.env["CLAUDE_CONFIG_DIR"]) ?? join(homedir(), ".claude"),
            sessionId: claudeRuntimeId,
          },
          observe: (event, paneCard) => {
            claude.observe(event)
            if (!paneCard || (event.kind === "append" && event.dispatchMessageId !== undefined)) {
              live.observe(event)
            }
          },
          appendedRow: (row) => claude.appendedRow(row),
          runsCommandRow: (row) => claude.runsCommandRow(row),
          runsUnreadPrompt: (row) => claude.runsUnreadPrompt(row),
          tagFor: (row) => live.messageOf(row),
          heldRow: (row) => live.heldRow?.(row),
        })
        link.onSessionId(() => live.capabilitiesChanged())
        link.onConnected(() => {
          live.capabilitiesChanged()
          if (paneInput !== undefined) claude.refreshStopState()
        })
        if (link.connected()) {
          live.capabilitiesChanged()
          if (paneInput !== undefined) claude.refreshStopState()
        }
      })
    }
    runtime = { identity, client, session, clientInstanceID }
    if (pane !== undefined && daemon !== undefined && !stopping) {
      claim = startLegionClaim({
        pane,
        sessionID: identity.id,
        daemon,
        client,
        clientInstanceID,
        session,
        signal: booting.signal,
        log: logLegionLine,
        stop: endPane,
        onFirstTurn: (started) => {
          reportFirstTurn = started
        },
      })
      void claim.booted.then(claimBooted.resolve)
    }
    if (stopping) await session.shutdown()
    await stopped.promise
  } finally {
    stop()
    await stopped.promise
    await linking
    await modLink?.close().catch(() => undefined)
    if (session === undefined && connection !== undefined) {
      await closeUnstartedConnection(connection)
    }
    await server.close().catch(() => undefined)
  }
}

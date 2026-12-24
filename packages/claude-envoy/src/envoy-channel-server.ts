import { type Stats, unwatchFile, watchFile } from "node:fs"
import { rm } from "node:fs/promises"
import { homedir } from "node:os"
import { join } from "node:path"
import { setImmediate as nextTurn } from "node:timers/promises"
import {
  AGENT_STREAM_LIMITS,
  DELIVERY_CAPABILITIES,
  type DeliveryCapability,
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
  inboundUnavailable,
  inboundUnavailableNoticeText,
  UNREACHED_RETRY_TEXT,
} from "@legion/envoy-client/inbound-outage"
import type { RelayOutage } from "@legion/envoy-client/listener-relay"
import { machineID } from "@legion/envoy-client/machine"
import {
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
import { type ModSession, modSession } from "./mod-session"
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
import { gatedStderr } from "./stop-gates"
import { recordTakenMessage, type TakenMessage } from "./taken-messages"
import {
  bridgeWithdrewReply,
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

const CHANNEL_INSTRUCTIONS =
  "Envoy delivers trusted, internal session and Dispatch events into this conversation. Use the Envoy tools for Envoy actions, and reach Dispatch through the `dispatch` command in Bash (`dispatch --help` lists its commands; the `using-dispatch` skill teaches them). Dispatch asks stay on Dispatch."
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

export function sessionCapabilities(session: {
  readonly pane: boolean
  readonly mod: boolean
}): readonly DeliveryCapability[] {
  if (!session.pane) return session.mod ? DELIVERY_CAPABILITIES : []
  return session.mod ? [...INBOX_CAPABILITIES, "btw"] : INBOX_CAPABILITIES
}

export interface ChannelNotification {
  readonly content: string
  readonly eventId?: string
  readonly nativeAttempt?: { readonly messageId: string; readonly attempt: number }
  readonly messageId?: string
  readonly publishedAt?: string
  readonly storedAt?: string
  readonly dispatchMessageId?: string
  readonly take?: TakenMessage
  readonly blocks?: readonly ModContentBlock[]
  readonly waitStart?: string
  readonly carried?: string
}

export function terminalNotifier(claude: Pick<ModSession, "show">): ChannelNotifier {
  return {
    notification: async ({ content, blocks, eventId, dispatchMessageId }) => {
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

export interface ChannelNotifier {
  notification(
    notification: ChannelNotification,
  ): Promise<ChannelNotificationOutcome> | Promise<void>
  card?(notification: ChannelNotification): Promise<ChannelNotificationOutcome | undefined>
  readonly queuesLines?: boolean
  announce?(frame: ChannelAnnouncement): () => void
}

export interface ChannelAnnouncement {
  readonly id?: string
  readonly nativeAttempt: { readonly messageId: string; readonly attempt: number }
  readonly waitStart: string
  readonly reason?: "undecided_input"
}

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
  | { readonly settlement: Promise<RelaySettlement | true> }
type PreparedChannelHandoff =
  | { readonly handoff: PreparedUserTurn["handoff"]; readonly modRun?: true }
  | { readonly settle: ReplyOnClose }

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
  result: Parameters<UserTurnRouterOptions["reply"]>[1],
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

export interface ChannelSession {
  readonly delivery: ChannelDelivery
  readonly turnStop?: ClaudeStop
  topics(): readonly string[]
  follow(topics: readonly string[]): Promise<FollowResult>
  unfollow(topics: readonly string[] | undefined): Promise<UnfollowResult>
  rememberRole(role: string): Promise<void>
  stopping(): boolean
  onRoleRegained(hook: RoleRegainHook): void
  capabilitiesChanged(): void
  observe(event: ModEvent): void
  messageOf(row: string): string | undefined
  heldRow?(row: string): Promise<void> | undefined
  shutdown(retainRegistration?: () => Promise<boolean>): Promise<void>
}

export interface ChannelSessionOptions {
  readonly identity: SessionIdentity
  readonly connection: ChannelConnection
  readonly notifier: ChannelNotifier
  readonly claudeStop?: ClaudeStopHost
  readonly capabilities: () => readonly DeliveryCapability[]
  readonly router?: (
    state: UserTurnState,
    reply: UserTurnRouterOptions["reply"],
    taken: UserTurnRouterOptions["taken"],
    stopsSettled: NonNullable<UserTurnRouterOptions["stopsSettled"]>,
  ) => UserTurnRouter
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
  readonly title?: SessionTitle
  readonly stampTitle?: (sessionId: string, title: string) => void
  readonly pluginVersion: string
  readonly pluginName: string
}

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

/** The tmux mod did not answer the read of its unread messages that admits a person's Send before
 *  its accept, as while Claude Code is stopped. Nothing of the Send was accepted, so this is no
 *  failed offer: the relay naks the frame as its own, and it comes again (`deliverRelayed`). */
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
  if (rendered.envelope?.source !== "dispatch" || rendered.delivery?.resource !== "message") {
    return undefined
  }
  return rendered.payloadShownAsText === undefined ? rendered.delivery.id : undefined
}

export function createChannelDelivery(input: {
  readonly identity: SessionIdentity
  readonly notifier: ChannelNotifier
  readonly reply: ChannelReply
  readonly routing?: () => UserTurnRouting | undefined
  readonly deliveryWritten?: ((deliveryKey: string | undefined) => void) | undefined
  readonly taken?: (take: TakenMessage) => void
  readonly dispatch?: ((ms: number) => Promise<DispatchClient | undefined>) | undefined
  readonly bridgeQueue?: boolean
  readonly unreadPersonMessages?: () => Promise<readonly string[]>
  readonly stderr: (line: string) => void
  readonly stopping?: () => boolean
  readonly stopAnswerSwitch?: StopAnswerSwitch
}): ChannelDeliveryPath {
  const armStopSwitch = input.stopAnswerSwitch ?? stopAnswerTimer
  const inbox: ChannelInboxEntry[] = []
  let tail = Promise.resolve()
  let preparing = Promise.resolve()
  const waiting = new Set<WaitingPersonDelivery>()
  const reservations = new Set<WaitingPersonDelivery>()
  const modHandoffs = new Map<string, string>()
  const stopHolds = new Set<Promise<void>>()
  const stopsInFlight = new Set<Promise<void>>()
  const namedByStops = new Map<string, UserTurnState>()
  const recordedByStops = new Map<string, UserTurnState>()
  const movedReplies = new Set<string>()
  const framedAttempt = new Map<string, string>()
  let readingUnread:
    | { readonly recipient: string; readonly promise: Promise<readonly string[]> }
    | undefined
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

  let ended: Promise<void> = Promise.resolve()
  const waitingModRuns = new Set<object>()
  const notStarted = new Set<() => void>()

  const queued = <T>(
    work: (release: () => void, earlier: Promise<void>) => Promise<T>,
  ): Promise<T> => {
    const slot = Promise.withResolvers<void>()
    const release = input.notifier.queuesLines === true ? slot.resolve : () => undefined
    const earlier = ended
    const run = tail.then(() => work(release, earlier))
    tail = slot.promise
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
        // The relay names an unanswered admission read in its own line, as no failed delivery.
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
    const delivered = deliveredDispatchMessage(rendered)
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
      ...(delivered === undefined ? {} : { dispatchMessageId: delivered }),
      ...(rendered.delivery?.resource === "message"
        ? { take: { sessionId: input.identity.id, messageId: rendered.delivery.id } }
        : {}),
    }
  }

  const readWhole = async (
    rendered: RenderInboundResult,
    raw: string,
    subject: string,
    recipient: string,
  ): Promise<RenderInboundResult> =>
    input.dispatch === undefined
      ? rendered
      : renderWithWholeBody(rendered, recipient, input.dispatch, (whole) =>
          renderInbound(raw, recipient, subject, whole),
        )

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
      return error instanceof DispatchWriteLandedError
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
    enqueue({ subject, raw, late, frame, deliveryKey }, lifetime) {
      const recipient = input.identity.id
      const waitStart = new Date().toISOString()
      const rendered = renderInbound(raw, recipient, subject)
      if (rendered.skip) return tail.then(() => false)
      if (rendered.rejectedDelivery !== undefined) {
        const rejected = rendered.rejectedDelivery
        input.stderr(
          `envoy-channel: rejecting malformed Dispatch targeted delivery ${rejected.id}\n`,
        )
        lifetime.started()
        const routing = input.routing?.()
        const key = handledAttemptKey(rejected.id, rejected.attempt)
        return actOnAttempt(key, async () => {
          if (!savedAttempt(routing, key))
            await input.reply(
              rejected,
              { error: "Invalid Dispatch targeted delivery frame" },
              recipient,
            )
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
        return tail.then(() => false)
      }
      if (late === true && passOverLateBtw(rendered)) return tail.then(() => "passed over" as const)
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
          reservedEntry.admission = preparing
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
            preparing,
          )
        }
        void reservedEntry.admission?.then(
          (outcome) => {
            if (outcome !== undefined) reservedEntry.result.resolve(outcome)
          },
          (error: unknown) => {
            waiting.delete(reservedEntry)
            releaseSlot(reservedEntry)
            reservedEntry.result.reject(error)
          },
        )
      }
      let releaseQueue: (() => void) | undefined
      let endAnnouncement: (() => void) | undefined
      let endsAtStart = false
      let stopWaiting: (() => void) | undefined
      let gone = false
      const startHandoff = (): void => {
        checkRecipient()
        if (entry !== undefined) waiting.delete(entry)
        lifetime.started()
        gone = true
        releaseQueue?.()
        stopWaiting?.()
        if (endsAtStart) endAnnouncement?.()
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
      const frameDone = Promise.withResolvers<void>()
      const prepared: Promise<PreparedChannelHandoff | undefined> | undefined =
        routing === undefined
          ? undefined
          : preparing.then<PreparedChannelHandoff | undefined>(async () => {
              checkRecipient()
              if (entry?.admission !== undefined) {
                const outcome = await entry.admission
                if (outcome !== undefined) return undefined
              }
              if (entry?.withdrawn) return undefined
              if (!isUserTurnCandidate(rendered)) {
                const btw = await routing.router.prepare(rendered, checkRecipient, startHandoff, {
                  frame,
                  handoffEnds: frameDone.promise,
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
                handoffEnds: frameDone.promise,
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
        preparing = prepared.then(
          () => undefined,
          () => undefined,
        )
      }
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
      let holding: Promise<unknown> | undefined
      const run = queued<ChannelDeliveryResult>(async (release, earlier) => {
        releaseQueue = release
        notStarted.delete(announceBlocked)
        const write = prepared === undefined ? undefined : await prepared
        if (entry?.admission !== undefined) {
          const outcome = await entry.admission
          if (outcome !== undefined) return outcome
        }
        if (entry?.withdrawn) return "withdrawn"
        if (write !== undefined && "settle" in write) return { settlement: write.settle() }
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
          write === undefined ? await readWhole(rendered, raw, subject, recipient) : rendered
        const outcome =
          write === undefined
            ? await guardWrite(async () => {
                startHandoff()
                input.deliveryWritten?.(deliveryKey)
                const card = { ...notification(shown, shown.content, frame), waitStart }
                return shown.envelope !== undefined && input.notifier.card !== undefined
                  ? input.notifier.card(card)
                  : input.notifier.notification(card)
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
        if (typeof outcome === "object" && outcome.outcome === "held") {
          const settlement = outcome.decided.then(() => {
            if (write === undefined && rendered.delivery?.resource === "message") {
              input.taken?.({ sessionId: recipient, messageId: rendered.delivery.id })
            }
            list(rendered)
            return true as const
          })
          holding = settlement
          return { settlement }
        }
        if (typeof outcome === "object") {
          if (write === undefined || rendered.delivery === undefined) {
            throw new Error(
              `the Legion inbox withdrew ${rendered.envelope?.event_id ?? "a line"}, which carries no person's message: ${outcome.reason}`,
            )
          }
          return await bridgeWithdrew(rendered.delivery, recipient, outcome.reason)
        }
        if (outcome === "withdrawn" || outcome === "refused") return outcome
        checkSession()
        if (
          write === undefined &&
          outcome === "taken" &&
          rendered.delivery?.resource === "message"
        ) {
          input.taken?.({ sessionId: recipient, messageId: rendered.delivery.id })
        }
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
        () => {
          if (holding === undefined) frameDone.resolve()
          else {
            void holding.then(
              () => frameDone.resolve(),
              () => frameDone.resolve(),
            )
          }
        },
        () => frameDone.resolve(),
      )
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
    },
    async stopsSettled() {
      if (stopsInFlight.size > 0) await Promise.all(stopsInFlight)
    },
    markWaitingPersonMessages(turn) {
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
              // A cannot-tell reply on its way counts as posted, as one Dispatch answered does.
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
    inbox() {
      return [...inbox]
    },
  }
}

const REDIAL_FLUSH_RETRY_MS = 250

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

export async function startChannelSession(options: ChannelSessionOptions): Promise<ChannelSession> {
  const { identity } = options
  let directSubject = legacyAgentSubject(identity.id)
  let connection = options.connection
  let followSession = options.followSession
  let connectionLost: LostConnection | undefined
  let reopening = false
  const lostConnections = new WeakSet<ChannelConnection>()
  const watchedConnections = new WeakSet<ChannelConnection>()
  let routing: UserTurnRouting | undefined
  const rowSyncs = new Set<NativeRowSync>()
  const userAgent = options.userAgent ?? CLAUDE_ENVOY_USER_AGENT
  const reply: UserTurnRouterOptions["reply"] = (target, result, acceptingSessionId) =>
    postDispatchReply(identity, options.configFile, target, result, userAgent, acceptingSessionId)
  const userTopics = new Set<string>()
  let heldRole: string | undefined
  let shuttingDown = options.startSignal?.aborted === true
  options.startSignal?.addEventListener(
    "abort",
    () => {
      shuttingDown = true
    },
    { once: true },
  )
  let shutdownStarted = false
  const sessionStderr = gatedStderr(() => shuttingDown)
  const terminalMod =
    options.claudeStop?.inboxSocket === undefined ? options.claudeStop?.tmux?.mod : undefined
  const landing = pendingWrites()
  const routers = new Set<UserTurnRouting["router"]>()
  const taken = (take: TakenMessage): Promise<void> =>
    landing.track(
      recordTakenMessage(options.stateDirectory, take).catch((error: unknown) => {
        sessionStderr(`envoy-channel: could not record message take — ${messageFor(error)}\n`)
      }),
    )
  const delivery = createChannelDelivery({
    identity,
    notifier: options.notifier,
    taken,
    reply: (target, result, recipient) =>
      postDispatchReply(
        { id: recipient, directory: identity.directory },
        options.configFile,
        target,
        result,
        userAgent,
        recipient,
      ),
    routing: () => routing,
    deliveryWritten: options.deliveryWritten,
    dispatch: options.dispatch,
    bridgeQueue: options.claudeStop !== undefined && bridgeSupportsStop(options.claudeStop),
    ...(terminalMod === undefined
      ? {}
      : { unreadPersonMessages: async () => (await terminalMod.stopState()).unread }),
    stderr: sessionStderr,
    stopping: () => shuttingDown,
  })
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
  const showNotice = (content: string, addressed?: string): Promise<void> =>
    shuttingDown ? Promise.resolve() : delivery.notice(content, addressed)
  const handoffFile =
    options.handoffPid === undefined
      ? undefined
      : sessionHandoffFile(options.stateDirectory, options.handoffPid)

  let registryWrites: Promise<unknown> = Promise.resolve()
  const serialized = <T>(write: () => Promise<T>): Promise<T> => {
    const result = registryWrites.then(() => write())
    registryWrites = result.catch(() => undefined)
    return result
  }

  const settleMs = options.registrationSettleMs ?? REGISTRATION_SETTLE_MS

  const shutdownSettleMs = Math.min(settleMs, SHUTDOWN_SETTLE_MS)

  const deregister = async (
    sessionID: string,
    settleFor = settleMs,
    timeoutMs?: number,
  ): Promise<void> => {
    await registrations.deregister(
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

  let stateWriter: ReplayStateWriter | undefined

  let handoffDeliveryPending = false

  const ledger: DeliveryLedger = createDeliveryLedger({
    host: {
      sessionID: () => (shuttingDown || ledgerBound !== identity.id ? undefined : identity.id),
      followedSubjects: () => replayFollowedSubjects(directSubject, userTopics),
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
      write: (change) => stateWriter?.ledger(change.snapshot()),
    },
  })

  const transcriptHoldsSend = async (
    sessionID: string,
    send: DispatchDelivery,
  ): Promise<boolean> => {
    if (routing?.state.nativeWritten(handledAttemptKey(send.id, send.attempt)) === true) return true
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
      (await routing?.router.answerGivenUp?.(send, drop)) === true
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
    stateWriter = replayStateWriter(file, snapshot)
    openRelay(sessionId, stateWriter, snapshot.consumer)
    ledgerBound = sessionId
    return rememberedTopics(snapshot.state?.topics)
  }

  const restoreTurns = async (): Promise<void> => {
    routing = undefined
    const build = options.router
    if (build === undefined) return
    const route = (state: UserTurnState): UserTurnRouting => {
      const router = build(state, reply, taken, () => delivery.stopsSettled())
      routers.add(router)
      return { router, state }
    }
    const closing = closingRelays.get(identity.id)?.turns
    if (closing !== undefined) {
      routing = route(closing)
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
    routing = route(state)
    void routing.router.recover()
  }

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
  let relay: Relay | undefined
  const closingRelays = new Map<
    string,
    { readonly closed: Promise<void>; readonly turns: UserTurnState | undefined }
  >()
  const relayOpen = (owner: Relay): boolean =>
    !shuttingDown && relay === owner && owner.sessionID === identity.id
  const closedRelayRefusal = (): CloseRefusal => (shuttingDown ? "shutdown" : "switch")

  const closeRemovedSubscriptions = async (frame: ConsumerFrame): Promise<void> => {
    await closeReplayedRemoval(frame, {
      sessionID: identity.id,
      relay: relay?.sessionID === identity.id ? relay.delivery : undefined,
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
    const state = routing?.state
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
      publish: (reply, body) => connection.publish(reply, encoder.encode(body)),
      persist: (snapshot) => {
        if (relay !== owner) return false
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
    relay = owner
    subscribeRelay(owner)
  }

  const subscribeRelay = (owner: Relay): void => {
    if (connection.isClosed()) {
      owner.subscription = undefined
      return
    }
    const subscription = connection.subscribe(owner.delivery.subject)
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
      if (shuttingDown || relay !== owner) return
      registrations.register().catch(() => {
        registrationFailed = true
      })
    }
  }

  const resubscribeRelay = async (): Promise<void> => {
    const owner = relay
    const previous = owner?.stopped
    if (owner === undefined || previous === undefined || owner.sessionID !== identity.id) return
    if (connectionLost !== undefined || connection.isClosed()) return
    try {
      subscribeRelay(owner)
    } catch (error) {
      owner.stopped = { error }
      return
    }
    const taken = owner.subscription
    const confirmed = await withTimeout(
      connection.flush(),
      options.handoffFlushTimeoutMs ?? HANDOFF_FLUSH_TIMEOUT_MS,
      "flushing NATS",
    ).then(
      () => true,
      () => false,
    )
    await nextTurn()
    if (relay !== owner || owner.subscription !== taken) return
    if (!confirmed) {
      taken?.unsubscribe()
      owner.subscription = undefined
      owner.stopped = previous
      return
    }
    owner.delivery.beginEpoch()
  }

  function closeRelay(): void {
    const owner = relay
    if (owner === undefined) return
    const refusal = closedRelayRefusal()
    relay = undefined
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
    closingRelays.set(owner.sessionID, { closed, turns: routing?.state })
    void closed.then(() => {
      if (closingRelays.get(owner.sessionID)?.closed !== closed) return
      closingRelays.delete(owner.sessionID)
      if (identity.id !== owner.sessionID) forgetBrokerSession(owner.sessionID)
    })
  }

  const renewRelayEpoch = (): void => {
    if (shuttingDown || relay === undefined) return
    relay.delivery.beginEpoch()
    registrations.register().catch((error: unknown) => {
      if (shuttingDown) return
      sessionStderr(
        `envoy-channel: could not register again after a reconnect (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
      )
    })
  }

  const takeDeliveryAnswer = (sessionID: string, asked: Relay, result: SubscribeResult): void => {
    if (sessionID !== identity.id || relay !== asked) return
    asked.delivery.answered(result.delivery)
  }

  const followedTopics: ChannelTopics = createChannelTopics(() => connection)
  let shortRegistryKeys: Map<string, string> | undefined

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
    if (topics.length > 0 && relay?.sessionID === identity.id) {
      relay.delivery.setFollowed(
        registrationTopics(
          directSubject,
          followedTopics.topics(),
          heldRole === undefined ? [] : [heldRole],
        ),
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
    const observed = shortRegistryKeys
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

  const inboundOutage = inboundUnavailable(
    (outage) => {
      const { line, told } = INBOUND_UNAVAILABLE_LINES[outage.kind]
      const retrying = registrations.retryingText(UNREACHED_RETRY_TEXT)
      sessionStderr(line(outage.why, retrying))
      showNotice(inboundUnavailableNoticeText(outage, retrying)).catch((noticeError: unknown) => {
        sessionStderr(
          `envoy-channel: the session could not be told ${told} — ${messageFor(noticeError)}\n`,
        )
      })
    },
    {
      restored: ({ kind }) => {
        const { line, told } = INBOUND_RESTORED_LINES[kind]
        sessionStderr(line)
        showNotice(inboundRestoredNoticeText(kind)).catch((noticeError: unknown) => {
          sessionStderr(
            `envoy-channel: the session could not be told ${told} — ${messageFor(noticeError)}\n`,
          )
        })
      },
      stopping: () => shuttingDown,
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

  let stampedTitle: { readonly sessionID: string; readonly title: string } | undefined
  let stampFailureReported = false

  const register = async (sent: RegistrationSend): Promise<SubscribeResult | undefined> => {
    if (shuttingDown) return
    if (handoffDeliveryPending && connectionLost === undefined) {
      await followSession?.()
      if (shuttingDown) return
      await restoreDelivery()
      handoffDeliveryPending = false
      await withTimeout(
        connection.flush(),
        options.handoffFlushTimeoutMs ?? HANDOFF_FLUSH_TIMEOUT_MS,
        "flushing NATS",
      ).catch((error: unknown) => {
        sessionStderr(
          `envoy-channel: could not confirm the relay subscription of ${identity.id} — ${natsFailureReason(error)}\n`,
        )
      })
      if (shuttingDown) return
    }
    const title = options.title?.(identity.id) ?? ""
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
    const sessionID = identity.id
    const lost = connectionLost
    const stopped = relay?.stopped
    const relayMissing =
      lost !== undefined
        ? lostConnectionReason(lost)
        : stopped === undefined
          ? undefined
          : natsFailureReason(stopped.error)
    const asking = relayMissing === undefined && relay?.sessionID === sessionID ? relay : undefined
    return registerWithRelay({
      relay: asking?.delivery,
      ...(relayMissing === undefined ? {} : { relayMissing }),
      ownAgentSubject: directSubject,
      followed: () => followedTopics.topics(),
      roles: heldRole === undefined ? [] : [heldRole],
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
      stopping: () => shuttingDown || sent.fenced(),
    })
  }

  const writeRoleRecord = async (file: string, role: string): Promise<void> => {
    if (shuttingDown) return
    await (options.writePersistedRole ?? writePersistedRole)(file, {
      session_id: identity.id,
      role,
      client_instance_id: options.clientInstanceID,
    })
  }

  const removeRoleRecord = async (file: string): Promise<void> => {
    if (shuttingDown) return
    await rm(file, { force: true })
  }

  let roleTransferFrom: string | undefined

  const restoreRole = async (previousSessionID: string): Promise<"settled" | "pending"> => {
    const previousFile = roleStateFile(options.stateDirectory, previousSessionID)
    const persisted = await readPersistedRole(previousFile)
    if (shuttingDown) return "pending"
    if (persisted === undefined) return "settled"
    if (
      !mayActOnRoleRecord(
        persisted.client_instance_id,
        options.clientInstanceID,
        heldRole !== undefined,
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
    if (shuttingDown) return "pending"
    if (!claim.claimed) {
      if (claim.holder === identity.id) return "pending"
      if (claim.holder !== persisted.session_id) await removeRoleRecord(previousFile)
      return "settled"
    }
    logRoleClaimWarnings(warnOnStderr, persisted.role, sessionID, claim.warnings)
    heldRole = persisted.role
    const currentFile = roleStateFile(options.stateDirectory, identity.id)
    if (previousFile !== currentFile) await removeRoleRecord(previousFile)
    await writeRoleRecord(currentFile, persisted.role)
    return "settled"
  }

  let regained: RoleRegainHook | undefined
  const fireRegained = (role: string, reason: RoleRegainReason): void => {
    const hook = regained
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
    if (shuttingDown) return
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
    if (heldRole === undefined) return
    const role = heldRole
    const holding = await options.client.getRole(role).catch(undefinedOnNotFound)
    if (shuttingDown) return
    if (roleHeldBy(holding, identity.id, options.clientInstanceID)) {
      await refreshRoleRecord()
      if (afterOutage && !shuttingDown) fireRegained(role, "reregistered")
      return
    }
    const sessionID = identity.id
    const result = await options.client.setRole({
      sessionID,
      role,
      soft: true,
      clientInstanceID: options.clientInstanceID,
    })
    if (shuttingDown) return
    if (!result.claimed) {
      if (result.holder !== identity.id) {
        heldRole = undefined
        await removeRoleRecord(roleStateFile(options.stateDirectory, identity.id))
        return
      }
      await refreshRoleRecord()
      return
    }
    logRoleClaimWarnings(warnOnStderr, role, sessionID, result.warnings)
    fireRegained(role, "reclaimed")
  }

  let roleTransferFailureReported = false
  const transferRole = async (): Promise<void> => {
    const from = roleTransferFrom
    if (from === undefined) return
    try {
      roleTransferFrom = (await restoreRole(from)) === "pending" ? from : undefined
      roleTransferFailureReported = false
    } catch (error) {
      if (!roleTransferFailureReported) {
        roleTransferFailureReported = true
        sessionStderr(
          `envoy-channel: could not take back the role held by ${from} (${messageFor(error)}); retrying every heartbeat\n`,
        )
      }
    }
  }

  const adoptHandoff = async (): Promise<string | undefined> => {
    if (handoffFile === undefined) return undefined
    const next = await readSessionHandoff(handoffFile)
    if (next === undefined || next === identity.id) return undefined
    if (connectionLost !== undefined) return undefined
    const previous = identity.id
    const previousSubject = directSubject
    const nextSubject = legacyAgentSubject(next)
    followedTopics.follow(nextSubject)
    try {
      await withTimeout(
        connection.flush(),
        options.handoffFlushTimeoutMs ?? HANDOFF_FLUSH_TIMEOUT_MS,
        "flushing NATS",
      )
      if (shuttingDown) {
        followedTopics.unfollow([nextSubject])
        return undefined
      }
      await deregister(previous)
    } catch (error) {
      followedTopics.unfollow([nextSubject])
      throw error
    }
    if (shuttingDown) {
      followedTopics.unfollow([nextSubject])
      return undefined
    }
    identity.set(next)
    shortRegistryKeys = undefined
    options.adopted?.(previous, next)
    directSubject = nextSubject
    closeRelay()
    if (!closingRelays.has(previous)) forgetBrokerSession(previous)
    handoffDeliveryPending = true
    followedTopics.unfollow([previousSubject])
    await restoreTurns()
    roleTransferFrom ??= previous
    return previous
  }

  let interestsRead = false

  const syncRegisteredInterests = async (): Promise<void> => {
    if (shuttingDown) return
    const registry = await options.client.getInterest(identity.id).catch(undefinedOnNotFound)
    if (shuttingDown) return
    const { topics, shortKeys } = registrySubscriptionTopics(registry?.topics)
    shortRegistryKeys = shortKeys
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
          topic === directSubject ||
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
        topic !== directSubject && !topic.startsWith(ROLE_TOPIC_PREFIX) && !followed.has(topic),
    )
    const released = releasedOnResume(shortReleases, state, userTopics)
    await releaseAtListener([...drifted, ...released], exactShortKeys, pendingShortKeys)
  }

  let heartbeatInFlight = false
  let heartbeatRequested = false
  let outageReported = false
  let registrationFailed = false
  const heartbeat = async (fromRetry = false): Promise<void> => {
    if (shuttingDown) return
    void routing?.router.recover()
    reopenConnection()
    if (heartbeatInFlight) return
    heartbeatInFlight = true
    const settleHeartbeat = registrations.heartbeatBegan()
    let registrationReachedNothing = false
    try {
      const handedOffFrom = await serialized(async () => {
        if (shuttingDown) return undefined
        const previous = await adoptHandoff()
        await resubscribeRelay()
        return previous
      })
      try {
        await registrations.register()
      } catch (error) {
        registrationFailed = true
        registrationReachedNothing = error instanceof EnvoyUnreachedError
        throw error
      }
      await serialized(async () => {
        if (shuttingDown) return
        if (handedOffFrom !== undefined) {
          await transferRole()
          sessionStderr(
            `envoy: session id changed ${handedOffFrom} -> ${identity.id}; re-registered\n`,
          )
        }
        if (shuttingDown) return
        await reassertRole(registrationFailed)
        if (shuttingDown) return
        await transferRole()
        await syncRegisteredInterests()
      })
      registrationFailed = false
      outageReported = false
      settleHeartbeat()
    } catch (error) {
      if (shuttingDown) return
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
  const requestHeartbeat = (): void => {
    if (heartbeatInFlight) heartbeatRequested = true
    else void heartbeat()
  }

  await restoreTurns()
  const remembered = await restoreDelivery()
  followedTopics.follow(directSubject)
  for (const topic of expandSubscriptionTopics(remembered)) {
    userTopics.add(topic)
    followedTopics.follow(topic)
  }
  await syncRegisteredInterests().catch((error: unknown) => {
    sessionStderr(
      `envoy-channel: could not read the registered interests (${messageFor(error)}); the next heartbeat retries\n`,
    )
  })
  const closedBeforeFlush = await flushThroughRedials(connection, options.startSignal)
  if (closedBeforeFlush !== undefined) {
    if (options.reopen === undefined) throw closedStart(closedBeforeFlush)
    const closeError = await closeErrorOf(connection)
    if (options.startSignal?.aborted === true) throw new Error(START_STOPPING)
    connectionClosed(connection, closeError ?? closedBeforeFlush.error)
  }
  await registrations.register().catch((error: unknown) => {
    registrationFailed = true
    sessionStderr(
      `envoy-channel: the first registration failed (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
    )
  })
  await serialized(async () => {
    try {
      roleTransferFrom = (await restoreRole(identity.id)) === "pending" ? identity.id : undefined
    } catch (error) {
      if (error instanceof UnparseableRoleRecordError) {
        sessionStderr(`envoy-channel: ${messageFor(error)}; the session starts without a role\n`)
      } else {
        roleTransferFrom = identity.id
        roleTransferFailureReported = true
        sessionStderr(
          `envoy-channel: could not restore the role (${messageFor(error)}); the next heartbeat retries\n`,
        )
      }
    }
  })
  for (const prune of [
    () => pruneStaleSessionHandoffs(options.stateDirectory),
    () => pruneStaleSessionTitles(options.stateDirectory),
    () => pruneStaleSessionTurns(options.stateDirectory),
    () => pruneStaleSessionRoles(options.stateDirectory, identity.id),
  ]) {
    if (shuttingDown) break
    await prune().catch((error: unknown) => {
      sessionStderr(`envoy-channel: could not prune stale session state (${messageFor(error)})\n`)
    })
  }
  const heartbeatTimer = setInterval(() => {
    void heartbeat()
  }, options.heartbeatMs)
  const handoffFileChanged = (current: Stats): void => {
    if (current.ino !== 0) requestHeartbeat()
  }
  if (handoffFile !== undefined) {
    watchFile(handoffFile, { interval: HANDOFF_POLL_MS }, handoffFileChanged)
    requestHeartbeat()
  }
  function connectionClosed(closed: ChannelConnection, closeError: unknown): void {
    if (shuttingDown || closed !== connection || lostConnections.has(closed)) return
    lostConnections.add(closed)
    connectionLost = { closeError, dialError: undefined }
    if (relay !== undefined) relay.subscription = undefined
    sessionStderr(
      `envoy-channel: the NATS connection closed for good (${lostConnectionReason(connectionLost)}); ${options.reopen === undefined ? "nothing dials a new one" : "dialing a new one"}\n`,
    )
    registrations.register().catch(() => {
      registrationFailed = true
    })
    reopenConnection()
  }

  function reopenConnection(): void {
    const lost = connectionLost
    const reopen = options.reopen
    if (lost === undefined || reopen === undefined || reopening || shuttingDown) return
    reopening = true
    void reopenFor(lost, reopen).finally(() => {
      reopening = false
      if (connectionLost !== undefined && connectionLost !== lost) reopenConnection()
    })
  }

  async function reopenFor(lost: LostConnection, reopen: ReopenConnection): Promise<void> {
    let reopened: ReopenedConnection
    try {
      reopened = await reopen((dialError) => {
        lost.dialError = dialError
      })
    } catch (error) {
      if (shuttingDown) return
      lost.dialError = error
      sessionStderr(
        `envoy-channel: gave up opening a new NATS connection (${natsFailureReason(error)}); dialing again at the next heartbeat\n`,
      )
      return
    }
    const live = reopened.connection
    if (shuttingDown) {
      void live.close().catch(() => undefined)
      return
    }
    connection = live
    followSession = reopened.followSession
    reopened.reportOutagesTo?.(inboundOutage)
    if (relay !== undefined && !handoffDeliveryPending) subscribeRelay(relay)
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
      if (shuttingDown || live !== connection || live.isClosed()) return false
      connectionLost = undefined
      relay?.delivery.beginEpoch()
      return true
    })
    if (!reconnected) return
    await registrations.register().catch((error: unknown) => {
      registrationFailed = true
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
  watchConnection(connection)

  return {
    delivery,
    ...(turnStop === undefined ? {} : { turnStop }),
    topics: () => followedTopics.topics(),
    async follow(topics) {
      if (shuttingDown) return { added: [], warnings: [] }
      const fresh: string[] = []
      for (const topic of expandSubscriptionTopics(topics)) {
        if (topic === directSubject || userTopics.has(topic)) continue
        userTopics.add(topic)
        followedTopics.follow(topic)
        fresh.push(topic)
      }
      let warnings: readonly string[] = []
      let registrationError: string | undefined
      try {
        if (!connection.isClosed()) await connection.flush()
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
      if (shuttingDown) return { removed: [] }
      const requested = topics === undefined ? [...userTopics] : expandSubscriptionTopics(topics)
      const removed = requested.filter((topic) => userTopics.delete(topic))
      const registryOnly = namedShortRegistryRemovals(
        topics === undefined ? undefined : requested,
        removed,
        shortRegistryKeys,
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
      regained = hook
    },
    capabilitiesChanged() {
      if (shuttingDown) return
      registrations.register().catch((error: unknown) => {
        if (shuttingDown) return
        sessionStderr(
          `envoy-channel: could not advertise this session's delivery modes (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
        )
      })
    },
    observe(event) {
      routing?.router.observe(event)
    },
    messageOf(row) {
      return routing?.state.messageOf(row)
    },
    heldRow(row) {
      return routing?.router.heldRow?.(row)
    },
    async rememberRole(role) {
      await serialized(async () => {
        if (shuttingDown) return
        heldRole = role
        await writeRoleRecord(roleStateFile(options.stateDirectory, identity.id), role)
      })
    },
    stopping() {
      return shuttingDown
    },
    async shutdown(retainRegistration) {
      if (shutdownStarted) return
      shutdownStarted = true
      shuttingDown = true
      turnStopLifetime?.abort()
      clearInterval(heartbeatTimer)
      registrations.stop()
      if (handoffFile !== undefined) unwatchFile(handoffFile, handoffFileChanged)
      closeRelay()
      const settleBy = Date.now() + shutdownSettleMs
      const deregistered = settledWithin(registryWrites, shutdownSettleMs)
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
      await stateWriter?.idle()
      for (const router of routers) await router.idle()
      await landing.idle()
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
  const notifier: ChannelNotifier = paneCards ?? terminalNotifier(claude)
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
    stopsSettled: NonNullable<UserTurnRouterOptions["stopsSettled"]>,
  ): UserTurnRouter => {
    const say = (text: string): void => serverStderr(`envoy-channel: ${text}\n`)
    const options: UserTurnRouterOptions = {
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
      const started = await startChannelSession({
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
      }).catch((error: unknown) => {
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

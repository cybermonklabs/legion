import { type Stats, unwatchFile, watchFile } from "node:fs"
import { appendFile, readFile, rm } from "node:fs/promises"
import { homedir } from "node:os"
import { join } from "node:path"
import { setImmediate as nextTurn } from "node:timers/promises"
import {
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
  type DeliveryReplyArgs,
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
  failureNoticeFields,
  releasedOnResume,
} from "@legion/envoy-client/delivery-ledger"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import { DispatchClient, DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http"
import { sessionDirectory as dispatchSessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state"
import { REGISTRATION_SETTLE_MS, SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import {
  hasErrnoCode,
  LoggableError,
  messageFor,
  natsFailureReason,
} from "@legion/envoy-client/errors"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import type { Binding, HostRead, RecordView } from "@legion/envoy-client/host/records"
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
  controllerNoticeRole,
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
import { isUserTurnCandidate } from "@legion/pi-shared/accept-user-turn"
import {
  handledAttemptKey,
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn"
import { findPushedBranchHead, paneHandoffReport } from "@legion/pi-shared/handoff-record"
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping"
import { StopUnreadError, untoldWithdrawals } from "@legion/pi-shared/stop-told"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { connect } from "@nats-io/transport-node"
import { z } from "zod"
import {
  type ModContentBlock,
  type ModEvent,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "../hooks/mod-protocol"
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
}
import { type AgentStreamRunner, startAgentStream } from "./agent-stream-runner"
import { rememberBounded } from "./bounded-set"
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
import { claudeHostRecordsFile, createClaudeHostRecords } from "./claude-host-records"
import { CLAUDE_SAVE_SOCKET, type ClaudeKeeper, createClaudeKeeper } from "./claude-keeper"
import {
  type ClaudeRecordDelivery,
  type ClaudeRecordDeliveryOptions,
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
  type DeliveryRecords,
  recordClaudeGap,
  untilAborted,
} from "./claude-record-delivery"
import {
  claudeRecordReplay,
  claudeRecordStateWriter,
  takeOverClaudeRecords,
} from "./claude-record-takeover"
import {
  claudeProjectDirectory,
  claudeSessionId,
  configuredValue,
  pluginDataDirectory,
} from "./claude-session"
import {
  bridgeSupportsStop,
  type ClaudeStop,
  type ClaudeStopHost,
  createClaudeStop,
  type StopQueueMark,
} from "./claude-stop"
import { inboundOffChannelSession, serveEnvoyOff } from "./envoy-off"
import { INBOUND_RESTORED_LINES, INBOUND_UNAVAILABLE_LINES } from "./inbound-outage-lines"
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
  INBOX_CAPABILITIES,
  INBOX_STOP_VARIABLE,
  INBOX_VARIABLE,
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
import { type ModLink, startModLink } from "./mod-link"
import { type ModSession, modSession, SHOW_TIMEOUT_MS } from "./mod-session"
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
  ACCEPT_TIMEOUT_MS,
  type ClaudeUserTurnRouterOptions,
  COMMAND_WAITING_MS,
  COMMAND_WAITING_VARIABLE,
  createUserTurnRouter,
  type PreparedUserTurn,
  pendingWrites,
  replyWarning,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "./user-turn-router"
import {
  pruneStaleSessionTurns,
  readUserTurnState,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "./user-turn-state"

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
  readonly messageId?: string
  readonly dispatchMessageId?: string
  readonly take?: TakenMessage
  readonly blocks?: readonly ModContentBlock[]
  readonly carried?: string
  readonly inputUuid?: string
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

export type ChannelNotificationOutcome =
  | "taken"
  | ChannelWithdrawal
  | { readonly outcome: "not-known"; readonly reason: string }
  | { readonly outcome: "repeat-pending"; readonly reason: string; readonly inputUuid: string }

export interface ChannelNotifier {
  notification(
    notification: ChannelNotification,
    relayDeliveryKey?: string,
  ): Promise<ChannelNotificationOutcome> | Promise<void>
  card?(notification: ChannelNotification): Promise<ChannelNotificationOutcome | undefined>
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
  | { readonly settlement: Promise<RelaySettlement> }
type PreparedChannelHandoff =
  | { readonly handoff: PreparedUserTurn["handoff"] }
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
  target: DispatchDelivery,
  result: Parameters<UserTurnRouterOptions["reply"]>[1],
  recipient: string,
) => Promise<void>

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
  markWaitingPersonMessages(): StopQueueMark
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
  shutdown(retainRegistration?: () => Promise<boolean>): Promise<void>
}

/** Opens one conversation's records, with what an earlier release kept already imported. */
export type OpenHostRecords = (input: {
  readonly binding: Binding
  readonly listenerTopics: () => Promise<readonly string[] | undefined>
}) => Promise<HostRead<{ readonly records: DeliveryRecords; readonly view: RecordView }>>

export interface ClaudeRecordsConfig {
  readonly configDir: string
  readonly requiresKeeper: boolean
  readonly keeper?: ClaudeKeeper
  readonly ready?: () => Promise<void>
}

export interface ChannelSessionOptions {
  readonly identity: SessionIdentity
  readonly connection: ChannelConnection
  readonly notifier: ChannelNotifier
  readonly claudeStop?: ClaudeStopHost
  readonly hostRecords?: ClaudeRecordsConfig | { readonly open: OpenHostRecords }
  readonly capabilities: () => readonly DeliveryCapability[]
  readonly router?: (
    state: UserTurnState,
    reply: UserTurnRouterOptions["reply"],
    taken: UserTurnRouterOptions["taken"],
    records?: ClaudeRecordRuntime,
  ) => UserTurnRouter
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
  delivery: DispatchDelivery,
  result: DeliveryReplyArgs,
  userAgent: string,
  acceptingSessionId?: string,
): Promise<void> {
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
    await postDeliveryReply(config, replySessionId, delivery, ordinaryReply, userAgent)
    return
  }
  await postDeliveryReply(config, replySessionId, delivery, result, userAgent)
}

export const DELIVERY_FAILED_LINE = "envoy-channel: a delivery failed — "

class ClosedRelayError extends Error {
  constructor() {
    super("the delivery's relay is closed")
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

interface WaitingPersonDelivery {
  readonly recipient: string
  readonly messageId: string
  readonly lifetime: ChannelDeliveryLifetime
  readonly result: PromiseWithResolvers<ChannelDeliveryResult>
  admission?: Promise<"refused" | undefined>
  admitted: boolean
  marks?: Set<Promise<void>>
  withdrawn: boolean
}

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
}): ChannelDeliveryPath {
  const inbox: ChannelInboxEntry[] = []
  let tail = Promise.resolve()
  let preparing = Promise.resolve()
  const waiting = new Set<WaitingPersonDelivery>()
  const reservations = new Set<WaitingPersonDelivery>()
  const stopHolds = new Set<Promise<void>>()
  const stopsInFlight = new Set<Promise<void>>()
  const namedByStops = new Set<string>()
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

  const queued = <T>(work: () => Promise<T>): Promise<T> => {
    const run = tail.then(work)
    tail = run.then(
      () => undefined,
      (error: unknown) => {
        if (error instanceof ClosedRelayError) return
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

  const notification = (rendered: RenderInboundResult, content: string): ChannelNotification => {
    const delivered = deliveredDispatchMessage(rendered)
    return {
      content,
      ...(rendered.envelope?.event_id === undefined ? {} : { eventId: rendered.envelope.event_id }),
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
    delivery: DispatchDelivery,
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

  const refuseFull = (delivery: DispatchDelivery, recipient: string): Promise<"refused"> =>
    refuse(
      delivery,
      recipient,
      "queue-full refusal",
      `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`,
    )

  const bridgeWithdrew = async (
    delivery: DispatchDelivery,
    recipient: string,
    reason: string,
  ): Promise<"withdrawn" | "refused"> => {
    if (stopsInFlight.size > 0) await Promise.all(stopsInFlight)
    if (namedByStops.delete(delivery.id)) return "withdrawn"
    const by = input.unreadPersonMessages === undefined ? "the Legion bridge" : "a Stop"
    return await refuse(
      delivery,
      recipient,
      "message's withdrawal",
      `Claude Code did not run this message: ${by} withdrew it (${reason}). Send it again to run it.`,
    )
  }

  const admitTerminal = async (
    entry: WaitingPersonDelivery,
    delivery: DispatchDelivery,
    unread: () => Promise<readonly string[]>,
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
        held.add(other.messageId)
      }
    }
    if (readingUnread?.recipient !== entry.recipient) {
      const promise = unread().finally(() => {
        if (readingUnread?.promise === promise) readingUnread = undefined
      })
      readingUnread = { recipient: entry.recipient, promise }
    }
    for (const id of await readingUnread.promise) held.add(id)
    if (!entry.lifetime.isOpen()) return undefined
    for (const other of reservations) {
      if (other.recipient === entry.recipient && other.lifetime.isOpen() && other.admitted) {
        held.add(other.messageId)
      }
    }
    if (held.size >= WITHDRAWABLE_MESSAGE_LIMIT && !held.has(entry.messageId)) {
      waiting.delete(entry)
      releaseSlot(entry)
      entry.lifetime.started()
      return await refuseFull(delivery, entry.recipient)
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
  ): Promise<RelaySettlement> => {
    try {
      const posted = await state.settleCommand(key, () =>
        movedReply(
          target,
          {
            body: MOVED_COMMAND_REFUSAL,
            command_outcome: "not_sent",
          },
          recipient,
        ),
      )
      return posted ? "done" : "nak"
    } catch (error) {
      input.stderr(
        `envoy-channel: could not record the refusal of slash command ${target.id} — ${messageFor(error)}\n`,
      )
      return "nak"
    }
  }

  return {
    enqueue({ subject, raw, late, frame, deliveryKey }, lifetime) {
      const recipient = input.identity.id
      const rendered = renderInbound(raw, recipient, subject)
      if (rendered.skip) return tail.then(() => false)
      if (rendered.rejectedDelivery !== undefined) {
        const rejected = rendered.rejectedDelivery
        input.stderr(
          `envoy-channel: rejecting malformed Dispatch targeted delivery ${rejected.id}\n`,
        )
        lifetime.started()
        return input
          .reply(rejected, { error: "Invalid Dispatch targeted delivery frame" }, recipient)
          .then(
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
      const candidate =
        input.bridgeQueue === true || input.unreadPersonMessages !== undefined
          ? routing?.router.withdrawalCandidate?.(rendered)
          : undefined
      let entry: WaitingPersonDelivery | undefined
      if (candidate !== undefined) {
        let reserved = 0
        for (const other of reservations) {
          if (other.recipient === recipient && other.lifetime.isOpen()) reserved += 1
        }
        if (reserved >= WITHDRAWABLE_MESSAGE_LIMIT) {
          lifetime.started()
          return refuseFull(candidate, recipient)
        }
        entry = {
          recipient,
          messageId: candidate.id,
          lifetime,
          result: Promise.withResolvers<ChannelDeliveryResult>(),
          admitted: input.unreadPersonMessages === undefined,
          withdrawn: false,
        }
        waiting.add(entry)
        reservations.add(entry)
        if (input.unreadPersonMessages !== undefined) {
          entry.admission = admitTerminal(entry, candidate, input.unreadPersonMessages)
          void entry.admission.catch(() => undefined)
        }
      }
      const startHandoff = (): void => {
        checkRecipient()
        if (entry !== undefined) waiting.delete(entry)
        lifetime.started()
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
          : preparing.then<PreparedChannelHandoff | undefined>(async () => {
              checkRecipient()
              if (entry?.admission !== undefined) {
                const outcome = await entry.admission
                if (outcome !== undefined) return undefined
              }
              if (entry?.withdrawn) return undefined
              if (!isUserTurnCandidate(rendered)) {
                return routing.router.prepare(rendered, checkRecipient, startHandoff, frame)
              }
              const target = rendered.delivery
              const { state } = routing
              const key = handledAttemptKey(target.id, target.attempt)
              if (state.command(key) !== undefined) {
                if (entry !== undefined) {
                  waiting.delete(entry)
                  releaseSlot(entry)
                }
                let settlement: Promise<RelaySettlement> | undefined
                const settle = (): Promise<RelaySettlement> =>
                  (settlement ??= settleReturnedCommand(state, key, target, recipient))
                lifetime.replyOnClose(settle)
                return { settle }
              }
              const turn = routing.router.prepare(
                rendered,
                checkRecipient,
                startHandoff,
                frame,
                guardWrite,
              )
              const recorded = turn.then(async (write) => {
                if (write === undefined && entry !== undefined) {
                  waiting.delete(entry)
                  releaseSlot(entry)
                }
                if (write?.acceptedKind !== "command") return write
                await state.queueCommand(key)
                return {
                  handoff: async () => {
                    await state.startCommand(
                      key,
                      checkRecipient,
                      () => {
                        startHandoff()
                        write.handoff()
                      },
                      async (start) => {
                        await guardWrite(async () => start())
                      },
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
                  return settleReturnedCommand(state, key, target, recipient)
                }
                if (write?.acceptedKind === "plain") {
                  await movedReply(target, { body: MOVED_ACCEPTED_SEND_REPLY }, recipient)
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
      const run = queued<ChannelDeliveryResult>(async () => {
        const write = prepared === undefined ? undefined : await prepared
        if (entry?.admission !== undefined) {
          const outcome = await entry.admission
          if (outcome !== undefined) return outcome
        }
        if (entry?.withdrawn) return "withdrawn"
        if (write !== undefined && "settle" in write) return { settlement: write.settle() }
        checkRecipient()
        const shown =
          write === undefined ? await readWhole(rendered, raw, subject, recipient) : rendered
        const outcome =
          write === undefined
            ? await guardWrite(async () => {
                startHandoff()
                input.deliveryWritten?.(deliveryKey)
                const card = notification(shown, shown.content)
                return shown.envelope !== undefined && input.notifier.card !== undefined
                  ? input.notifier.card(card)
                  : input.notifier.notification(card, deliveryKey)
              })
            : await write.handoff()
        if (typeof outcome === "object" && outcome.outcome !== "withdrawn") {
          throw new Error(`Claude input remains unconfirmed: ${outcome.reason}`)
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
      if (entry === undefined) return run
      const reservedEntry = entry
      void run.then(
        (outcome) => {
          waiting.delete(reservedEntry)
          releaseSlot(reservedEntry)
          reservedEntry.result.resolve(outcome)
        },
        (error: unknown) => {
          waiting.delete(reservedEntry)
          releaseSlot(reservedEntry)
          reservedEntry.result.reject(error)
        },
      )
      return reservedEntry.result.promise
    },
    markWaitingPersonMessages() {
      const captured: WaitingPersonDelivery[] = []
      const hold = Promise.withResolvers<void>()
      for (const entry of waiting) {
        if (entry.recipient !== input.identity.id || !entry.lifetime.isOpen()) continue
        entry.marks ??= new Set()
        entry.marks.add(hold.promise)
        captured.push(entry)
      }
      if (input.unreadPersonMessages !== undefined) stopHolds.add(hold.promise)
      stopsInFlight.add(hold.promise)
      return {
        async ids() {
          await Promise.allSettled(captured.map((entry) => entry.admission))
          return captured
            .filter((entry) => entry.admitted && !entry.withdrawn && entry.lifetime.isOpen())
            .map((entry) => entry.messageId)
        },
        finish(stopped) {
          const withdrawn: string[] = []
          for (const entry of captured) {
            if (
              !entry.marks?.delete(hold.promise) ||
              stopped === undefined ||
              !entry.admitted ||
              entry.withdrawn ||
              !waiting.has(entry) ||
              !entry.lifetime.isOpen()
            ) {
              continue
            }
            entry.withdrawn = true
            waiting.delete(entry)
            releaseSlot(entry)
            entry.lifetime.started()
            entry.result.resolve("withdrawn")
            withdrawn.push(entry.messageId)
          }
          for (const id of stopped ?? []) {
            rememberBounded(namedByStops, id, WITHDRAWABLE_MESSAGE_LIMIT)
          }
          stopHolds.delete(hold.promise)
          stopsInFlight.delete(hold.promise)
          hold.resolve()
          return withdrawn
        },
      }
    },
    notice(content, addressed) {
      return queued(async () => {
        if (input.stopping?.() === true) return
        if (addressed !== undefined && addressed !== input.identity.id) {
          throw new Error(
            `the notice names session ${addressed}, and this process serves ${input.identity.id}`,
          )
        }
        if (input.notifier.card !== undefined) {
          await input.notifier.card({ content })
        } else {
          await input.notifier.notification({ content })
        }
      })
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

const HELD_ROW_OPERATIONS = ["mod-before-next", "mod-before-write", "mod-row-written"] as const
type HeldRowOperation = (typeof HELD_ROW_OPERATIONS)[number]

const RowHoldSchema = z.object({
  operation: z.enum(HELD_ROW_OPERATIONS),
  action: z.literal("hold"),
  dispatchMessageId: z.string().optional(),
})

async function proofHoldsRow(
  directory: string,
  operation: HeldRowOperation,
  messageId: string,
): Promise<boolean> {
  let control: unknown
  try {
    control = JSON.parse(await readFile(join(directory, "control.json"), "utf8"))
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    // The driver is part way through writing the file, so it is read again.
    if (error instanceof SyntaxError) return true
    throw error
  }
  const hold = RowHoldSchema.safeParse(control)
  return (
    hold.success &&
    hold.data.operation === operation &&
    (hold.data.dispatchMessageId ?? messageId) === messageId
  )
}

/**
 * Saves which message a row carries: before Claude Code writes the row where the mod's hook sees it, and on both sides
 * of the write for a note. Only where the packaged proof names its directory does it log each step there, and hold a
 * step while `control.json` asks: before the write, and between a note's row and the save of its UUID.
 */
export async function attributeModRow(
  row: ModRowAttribution,
  host: {
    readonly sessionId: string
    readonly attribute: (row: ModRowAttribution) => Promise<string | undefined>
    readonly messageOf: (token: string) => string | undefined
    readonly warn: (text: string) => void
    readonly stopping: () => boolean
  },
): Promise<ModRowAttributionAnswer> {
  const proof = configuredValue(process.env["LEGION_HOST_RECORDS_PROOF_DIR"])
  const step = async (
    operation: "mod-row-written" | `mod-${ModRowAttribution["phase"]}`,
    dispatchMessageId: string,
  ): Promise<void> => {
    if (proof === undefined) return
    const { token: _, phase: __, ...named } = row
    const event = {
      at: Date.now(),
      operation,
      pid: process.pid,
      binding: { sessionId: host.sessionId, journalId: host.sessionId },
      ...named,
      dispatchMessageId,
    }
    await appendFile(join(proof, "events.jsonl"), `${JSON.stringify(event)}\n`, { mode: 0o600 })
    const held = HELD_ROW_OPERATIONS.find((each) => each === operation)
    if (held === undefined) return
    while (!host.stopping() && (await proofHoldsRow(proof, held, dispatchMessageId))) {
      await Bun.sleep(10)
    }
  }
  const named = host.messageOf(row.token)
  if (row.phase === "after-write" && named !== undefined) await step("mod-row-written", named)
  let dispatchMessageId: string | undefined
  try {
    dispatchMessageId = await host.attribute(row)
  } catch (error) {
    host.warn(`could not save which message a person's row carries — ${messageFor(error)}`)
  }
  if (dispatchMessageId === undefined) return { saved: false }
  if (proof === undefined) return { saved: true }
  await step(`mod-${row.phase}`, dispatchMessageId)
  return { saved: true, trace: true }
}

/** Host records find a message's row by the transcript's id, so only a session served under it keeps them. */
export function sessionHostRecords(session: {
  readonly served: string
  readonly transcript: string
  readonly configDir: string
  readonly requiresKeeper: boolean
  readonly bridge?: Pick<ReturnType<typeof createInboxNotifier>, "capabilities"> | undefined
}): ClaudeRecordsConfig | undefined {
  const { bridge, configDir, requiresKeeper } = session
  if (session.served !== session.transcript) return undefined
  return {
    configDir,
    requiresKeeper,
    ...(bridge === undefined
      ? {}
      : {
          ready: async () => {
            const offered = await bridge.capabilities()
            if (!offered.inputUuid || !offered.correlatedAnswers) {
              throw new Error(
                "the Legion bridge has no stable input UUID and correlated-answer capability",
              )
            }
          },
        }),
  }
}

class RecordsClosedError extends Error {
  constructor(reason: string) {
    super(`durable delivery is disconnected: ${reason}`)
  }
}

function openClaudeRecords(config: ClaudeRecordsConfig, stateDirectory: string): OpenHostRecords {
  return async ({ binding, listenerTopics }) => {
    await config.ready?.()
    const keeper =
      config.keeper ??
      (config.requiresKeeper ? createClaudeKeeper({ sessionId: binding.sessionId }) : undefined)
    const pod = keeper === undefined ? {} : { keeper }
    const { configDir } = config
    const records = createClaudeHostRecords({ binding, configDir, ...pod })
    const restored = await takeOverClaudeRecords({
      binding,
      records,
      recordsFile: claudeHostRecordsFile(configDir, binding.sessionId),
      stateDirectory,
      ...pod,
      listenerTopics,
    })
    return restored.kind === "found"
      ? { kind: "found", value: { records, view: restored.value } }
      : restored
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
  // A resumed session gets its mail before its mod connects, and three failed deliveries give a message up.
  const unreadPersonMessages =
    terminalMod === undefined
      ? undefined
      : async () => (await terminalMod.stopState(SHOW_TIMEOUT_MS)).unread
  const landing = pendingWrites()
  const routers = new Set<UserTurnRouting["router"]>()
  const taken = (take: TakenMessage): Promise<void> =>
    landing.track(
      recordTakenMessage(options.stateDirectory, take).catch((error: unknown) => {
        sessionStderr(`envoy-channel: could not record message take — ${messageFor(error)}\n`)
      }),
    )
  let recorded: ClaudeRecordRuntime | undefined
  const recordRuntimes = new Set<ClaudeRecordRuntime>()
  const retireRecords = (active: ClaudeRecordRuntime | undefined): void => {
    if (active === undefined) return
    void active
      .idle()
      .then(() => active.close())
      .finally(() => recordRuntimes.delete(active))
      .catch(() => undefined)
  }
  const recordsEnd = new AbortController()
  const closeRecords = (): Promise<unknown> => {
    recordsEnd.abort()
    return Promise.all(Array.from(recordRuntimes, (active) => active.close()))
  }
  if (options.startSignal?.aborted === true) void closeRecords()
  else options.startSignal?.addEventListener("abort", closeRecords, { once: true })
  let recordDelivery: ClaudeRecordDelivery | undefined
  let tellUntold: (() => Promise<void>) | undefined
  let recordsFailure: string | undefined
  const legacyDelivery = createChannelDelivery({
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
    ...(unreadPersonMessages === undefined ? {} : { unreadPersonMessages }),
    stderr: sessionStderr,
    stopping: () => shuttingDown,
  })
  const delivery: ChannelDeliveryPath = {
    enqueue: (frame, lifetime) => (recordDelivery ?? legacyDelivery).enqueue(frame, lifetime),
    inbox: () => (recordDelivery ?? legacyDelivery).inbox(),
    notice: (content, addressed) => (recordDelivery ?? legacyDelivery).notice(content, addressed),
    markWaitingPersonMessages: () => (recordDelivery ?? legacyDelivery).markWaitingPersonMessages(),
  }
  const turnStopLifetime = options.claudeStop === undefined ? undefined : new AbortController()
  const stopHost =
    options.claudeStop === undefined
      ? undefined
      : createClaudeStop({
          ...options.claudeStop,
          sessionId: () => identity.id,
          markWaiting: delivery.markWaitingPersonMessages,
          log: sessionStderr,
          signal: turnStopLifetime?.signal,
        })
  const turnStop: ClaudeStop | undefined =
    stopHost === undefined
      ? undefined
      : {
          get capability() {
            return stopHost.capability
          },
          ...(stopHost.watchTurns === undefined ? {} : { watchTurns: stopHost.watchTurns }),
          async stopTurn(turn) {
            const records = recordDelivery
            const outcome = await stopHost.stopTurn(turn)
            if (outcome.outcome !== "stopped" || records === undefined) return outcome
            return {
              outcome: "stopped",
              withdrawn: await records.savedWithdrawals(outcome.withdrawn),
            }
          },
        }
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
    void showNotice(gapNoticeText(notice)).catch((error: unknown) => {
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

  interface RestoredDelivery {
    readonly sessionID: string
    readonly state: ReplayStateWriter
    readonly snapshot: ConsumerDeliverySnapshot
  }
  let unopened: RestoredDelivery | undefined

  const restoreRecords = async (
    config: NonNullable<ChannelSessionOptions["hostRecords"]>,
    sessionId: string,
  ): Promise<ReplayStateFile | undefined> => {
    const binding = { sessionId, journalId: sessionId }
    const openRecords =
      "open" in config ? config.open : openClaudeRecords(config, options.stateDirectory)
    const open = async () => {
      const found = await openRecords({
        binding,
        listenerTopics: async () =>
          (await options.client.getInterest(sessionId).catch(undefinedOnNotFound))?.topics,
      })
      if (found.kind === "found") return found.value
      throw new Error(
        found.kind === "unavailable" ? found.reason : "the records did not initialize",
      )
    }
    let opened: Awaited<ReturnType<typeof open>>
    try {
      opened = await untilAborted(open(), recordsEnd.signal)
    } catch (error) {
      const reason = messageFor(error)
      if (recordsFailure !== reason) {
        sessionStderr(`envoy-channel: durable delivery is disconnected — ${reason}\n`)
      }
      recordsFailure = reason
      throw new RecordsClosedError(reason)
    }
    recordsFailure = undefined
    if (shuttingDown) return undefined
    const active = createClaudeRecordRuntime({
      binding,
      records: opened.records,
      log: (line) => sessionStderr(`envoy-channel: ${line}\n`),
    })
    recorded = active
    recordRuntimes.add(active)
    const replyAs: ClaudeRecordDeliveryOptions["reply"] = (target, result, recipient) =>
      postDispatchReply(
        { id: recipient, directory: identity.directory },
        options.configFile,
        target,
        result,
        userAgent,
        recipient,
      )
    tellUntold = untoldWithdrawals(opened.view, active.now(), {
      sessionId,
      dispatch: async () => await options.dispatch?.(ACCEPT_TIMEOUT_MS),
      isCommand: (body) => body.startsWith("/"),
      tell: (target, notice) => replyAs(target, { error: notice }, sessionId),
      save: active.complete,
      failed: (messageId, error) =>
        sessionStderr(
          `envoy-channel: could not settle what the person of message ${messageId} heard of a Stop — ${messageFor(error)}\n`,
        ),
    })
    recordDelivery = createClaudeRecordDelivery({
      identity,
      runtime: () => active,
      notifier: options.notifier,
      router: () => routing?.router,
      reply: replyAs,
      ...(options.dispatch === undefined ? {} : { dispatch: options.dispatch }),
      ...(options.deliveryWritten === undefined
        ? {}
        : { deliveryWritten: options.deliveryWritten }),
      ...(unreadPersonMessages === undefined ? {} : { unreadPersonMessages }),
      stderr: sessionStderr,
      stopping: () => shuttingDown,
    })
    await restoreTurns()
    const replay = claudeRecordReplay(opened.view)
    stateWriter = claudeRecordStateWriter(active, replay)
    return replay
  }

  const restoreReplay = async (sessionId: string): Promise<ReplayStateFile> => {
    const file = replayStateFile(options.stateDirectory, sessionId)
    const replay = await readReplayState(file).catch((error: unknown): ReplayStateFile => {
      sessionStderr(
        `envoy-channel: could not read the delivery state (${messageFor(error)}); this session's record starts over\n`,
      )
      return { ledger: [] }
    })
    stateWriter = replayStateWriter(file, replay)
    return replay
  }

  const restoreDelivery = async (): Promise<RestoredDelivery | undefined> => {
    const sessionID = identity.id
    if (unopened?.sessionID === sessionID) return unopened
    const replay =
      options.hostRecords === undefined
        ? await restoreReplay(sessionID)
        : await restoreRecords(options.hostRecords, sessionID)
    if (replay === undefined || stateWriter === undefined) return undefined
    ledger.restore(replay)
    ledgerBound = sessionID
    for (const topic of expandSubscriptionTopics(rememberedTopics(replay.state?.topics))) {
      userTopics.add(topic)
      followedTopics.follow(topic)
    }
    unopened = {
      sessionID,
      state: stateWriter,
      snapshot: { ...replay.consumer, follows: { ...replay.consumer?.follows } },
    }
    return unopened
  }

  const restoreTurns = async (): Promise<void> => {
    routing = undefined
    const build = options.router
    if (build === undefined) return
    if (options.hostRecords !== undefined) {
      const active = recorded
      if (active === undefined) return
      // A router is idle once two calls give it the same promise, so each call returns this one.
      const nothingQueued = Promise.resolve()
      const state: UserTurnState = {
        handled: () => false,
        handle: async () => {
          throw new Error("Claude acceptance must use HostRecords")
        },
        command: () => undefined,
        queueCommand: async () => {
          throw new Error("Claude commands must use HostRecords")
        },
        startCommand: async () => {
          throw new Error("Claude commands must use HostRecords")
        },
        settleCommand: async () => {
          throw new Error("Claude commands must use HostRecords")
        },
        messageOf: active.messageOf,
        delivered: async () => {
          throw new Error("Claude row attribution must use HostRecords")
        },
        idle: () => nothingQueued,
      }
      const router = build(state, reply, taken, active)
      routers.add(router)
      routing = { router, state }
      return
    }
    const route = (state: UserTurnState): UserTurnRouting => {
      const router = build(state, reply, taken)
      routers.add(router)
      return { router, state }
    }
    const closing = closingRelays.get(identity.id)?.turns
    if (closing !== undefined) {
      routing = route(closing)
      return
    }
    const file = userTurnStateFile(options.stateDirectory, identity.id)
    const restored = await readUserTurnState(file).catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: could not read this session's record of the messages it took (${messageFor(error)}); its messages arrive as cards\n`,
      )
      return undefined
    })
    if (restored === undefined) return
    for (const row of restored.rows) {
      taken({ sessionId: identity.id, messageId: row.message_id })
    }
    routing = route(userTurnState(file, restored))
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
    if (recorded !== undefined) {
      const handoff: RelayHandoff = {
        frame,
        claim: { release() {}, settle() {} },
        handed: false,
        replyOnClose: undefined,
      }
      owner.handoffs.add(handoff)
      try {
        const pending = delivery.enqueue(
          {
            subject: frame.subject,
            raw: frame.data,
            late: frame.late,
            frame,
            deliveryKey: deliveryIdentity(frame.data)?.dedupe_key,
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
        await pending
        frame.done()
        owner.delivery.persist()
      } catch (error) {
        if (!relayOpen(owner)) {
          await finishClosedHandoff(handoff, closedRelayRefusal())
          return
        }
        if (error instanceof StopUnreadError) {
          frame.nak("other")
          return
        }
        throw error
      } finally {
        owner.handoffs.delete(handoff)
      }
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
      throw error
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
    { sessionID, state, snapshot }: RestoredDelivery,
    topics: readonly string[],
  ): void => {
    closeRelay()
    let gapRegistrationPending = false
    const records = recorded
    const consumer: ConsumerDelivery = createConsumerDelivery({
      sessionID,
      ledger:
        options.hostRecords === undefined
          ? ledger
          : {
              delivered: () => false,
              liveFailed: async (sessionId, envelope, error) => {
                if (records === undefined || sessionId !== records.binding.sessionId) return false
                if (!(await ledger.liveFailed(sessionId, envelope, error))) return false
                await records.complete(
                  frameIdentity(sessionId, renderInbound(JSON.stringify(envelope), sessionId)),
                  { kind: "failed", shown: false, reason: messageFor(error) },
                )
                return true
              },
            },
      host: {
        deliver: (frame) => deliverRelayed(owner, frame),
        gap: tellGapNotice,
        ...(records === undefined
          ? {}
          : {
              durableGap: async (
                notice: ConsumerGapNotice & {
                  readonly key: { readonly stream_id: string; readonly sequence: number }
                },
              ) => {
                await recordClaudeGap(
                  records,
                  options.notifier,
                  notice,
                  JSON.stringify([notice.key.stream_id, notice.key.sequence]),
                )
                gapRegistrationPending = true
              },
            }),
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
        if (gapRegistrationPending) {
          gapRegistrationPending = false
          void registrations.register().catch((error: unknown) => {
            sessionStderr(`envoy-channel: could not confirm the saved gap — ${messageFor(error)}\n`)
          })
        }
        return true
      },
    })
    consumer.restore(snapshot)
    const owner: Relay = {
      sessionID,
      delivery: consumer,
      handoffs: new Set(),
      state,
      subscription: undefined,
      stopped: undefined,
    }
    relay = owner
    consumer.adoptFollows(topics)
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

  const topicsOfRole = (role: string): string[] =>
    followedTopics.topics().filter((topic) => controllerNoticeRole(topic) === role)

  const holdRole = (role: string): void => {
    heldRole = role
    if (relay?.sessionID === identity.id) relay.delivery.resumeFollows(topicsOfRole(role))
  }

  const endRole = (role: string): void => {
    if (relay?.sessionID !== identity.id) return
    relay.delivery.endFollowsAt(topicsOfRole(role), Date.now())
  }

  // The listener registers a controller's notice topic only for the holder of its role, so while
  // the role is not held here only this filter keeps the notices that the session is owed.
  const setRelayFollowed = (delivery: ConsumerDelivery, topics: Iterable<string>): void => {
    const withheld = followedTopics.topics().filter((topic) => {
      const role = controllerNoticeRole(topic)
      return role !== undefined && role !== heldRole
    })
    delivery.setFollowed([...topics, ...withheld])
  }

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
      setRelayFollowed(
        relay.delivery,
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

  let startOpening: Promise<void> | undefined

  const register = async (sent: RegistrationSend): Promise<SubscribeResult | undefined> => {
    if (shuttingDown) return
    const opening = startOpening
    startOpening = undefined
    if (relay?.sessionID !== identity.id && connectionLost === undefined) {
      if (handoffDeliveryPending) {
        await followSession?.()
        if (shuttingDown) return
      }
      try {
        await (opening ?? openDelivery())
      } catch (error) {
        if (!(error instanceof RecordsClosedError) && sent.counts()) inboundOutage.refused(error)
        throw error
      }
      if (shuttingDown) return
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
      relay:
        asking === undefined
          ? undefined
          : {
              ...asking.delivery,
              setFollowed: (topics) => setRelayFollowed(asking.delivery, topics),
            },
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
      if (claim.holder !== persisted.session_id) {
        endRole(persisted.role)
        await removeRoleRecord(previousFile)
      }
      return "settled"
    }
    logRoleClaimWarnings(warnOnStderr, persisted.role, sessionID, claim.warnings)
    holdRole(persisted.role)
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
        endRole(role)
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
    const leaving = recorded
    const leavingState = stateWriter
    userTopics.clear()
    followedTopics.unfollow([])
    followedTopics.follow(nextSubject)
    unopened = undefined
    ledgerBound = undefined
    if (options.hostRecords !== undefined) {
      recorded = undefined
      recordDelivery = undefined
      tellUntold = undefined
      stateWriter = undefined
    }
    identity.set(next)
    shortRegistryKeys = undefined
    options.adopted?.(previous, next)
    directSubject = nextSubject
    closeRelay()
    if (leaving !== undefined) {
      void Promise.resolve(closingRelays.get(previous)?.closed)
        .then(() => leavingState?.idle())
        .then(() => retireRecords(leaving))
        .catch(() => retireRecords(leaving))
    }
    if (!closingRelays.has(previous)) forgetBrokerSession(previous)
    handoffDeliveryPending = true
    await restoreTurns()
    roleTransferFrom ??= previous
    return previous
  }

  const registeredInterests = async () => {
    if (shuttingDown) return undefined
    const registry = await options.client.getInterest(identity.id).catch(undefinedOnNotFound)
    if (shuttingDown) return undefined
    const { topics, shortKeys } = registrySubscriptionTopics(registry?.topics)
    shortRegistryKeys = shortKeys
    const state = ledger.state()
    return {
      topics,
      state,
      exactShortKeys: shortKeysForRetry(state.unreleasedShortKeys, shortKeys),
      shortReleases: shortKeys === undefined ? [] : expandSubscriptionTopics([...shortKeys.keys()]),
    }
  }

  const adoptRegisteredInterests = async (): Promise<void> => {
    const registered = await registeredInterests()
    if (registered === undefined) return
    const { topics, state, exactShortKeys, shortReleases } = registered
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
    try {
      await releaseAtListener(released, exactShortKeys, state.unreleasedShortKeys)
    } catch (error) {
      process.stderr.write(
        `envoy-channel: could not release the topics this session unfollowed (${messageFor(error)}); the next heartbeat releases them\n`,
      )
    }
  }

  const syncRegisteredInterests = async (): Promise<void> => {
    const registered = await registeredInterests()
    if (registered === undefined) return
    const { topics, state, exactShortKeys, shortReleases } = registered
    const followed = new Set(followedTopics.topics())
    const drifted = topics.filter(
      (topic) =>
        topic !== directSubject && !topic.startsWith(ROLE_TOPIC_PREFIX) && !followed.has(topic),
    )
    const released = releasedOnResume(shortReleases, state, userTopics)
    await releaseAtListener([...drifted, ...released], exactShortKeys, state.unreleasedShortKeys)
  }

  const openDelivery = async (): Promise<void> => {
    const delivery = await restoreDelivery()
    if (delivery === undefined) return
    // A restarted session's consumer can deliver as soon as the relay opens, and a post on a topic
    // not known here by then is answered as done and never shown.
    await adoptRegisteredInterests()
    if (shuttingDown) return
    openRelay(
      delivery,
      followedTopics.topics().filter((topic) => topic !== directSubject),
    )
    unopened = undefined
    void recorded?.displaysConfirmed().catch(() => undefined)
    void tellUntold?.()
  }

  let heartbeatInFlight = false
  let heartbeatRequested = false
  let outageReported = false
  let registrationFailed = false
  const heartbeat = async (fromRetry = false): Promise<void> => {
    if (shuttingDown) return
    reopenConnection()
    void tellUntold?.()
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

  followedTopics.follow(directSubject)
  await restoreTurns()
  startOpening = openDelivery()
  await startOpening.catch(() => undefined)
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

  // From here `shutdown` ends these waits, after it has given the last saves their time.
  options.startSignal?.removeEventListener("abort", closeRecords)

  return {
    delivery,
    ...(turnStop === undefined ? {} : { turnStop }),
    topics: () => followedTopics.topics(),
    async follow(topics) {
      if (shuttingDown) return { added: [], warnings: [] }
      const sessionID = identity.id
      const fresh: string[] = []
      for (const topic of expandSubscriptionTopics(topics)) {
        if (topic === directSubject || userTopics.has(topic)) continue
        userTopics.add(topic)
        followedTopics.follow(topic)
        fresh.push(topic)
      }
      if (relay?.sessionID === sessionID) relay.delivery.resumeFollows(fresh)
      else if (unopened?.sessionID === sessionID) {
        for (const topic of fresh) unopened.snapshot.follows[topic] ??= Date.now()
      }
      // Saved before the registration, so a session that changes meanwhile keeps its own follow.
      if (fresh.length > 0) await ledger.followedChanged()
      const sameSession = (): void => {
        if (identity.id !== sessionID) {
          throw new Error("the session changed before the listener registered the follow")
        }
      }
      let warnings: readonly string[] = []
      let registrationError: string | undefined
      try {
        if (!connection.isClosed()) await connection.flush()
        sameSession()
        const answer = await registrations.register()
        sameSession()
        if (answer !== undefined) warnings = warningsForNamedTopics(answer, topics)
      } catch (error) {
        registrationError = messageFor(error)
      }
      if (fresh.length > 0 && identity.id === sessionID) await ledger.followedChanged()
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
    async rememberRole(role) {
      await serialized(async () => {
        if (shuttingDown) return
        holdRole(role)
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
      recordsEnd.abort()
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
      if (options.hostRecords !== undefined) {
        await settledWithin(
          Promise.all([
            ...Array.from(recordRuntimes, (active) => active.idle()),
            stateWriter?.idle(),
          ]),
          Math.max(0, settleBy - Date.now()),
        )
        await settledWithin(closeRecords(), Math.max(0, settleBy - Date.now()))
      }
      await stateWriter?.idle()
      for (const router of routers) await router.idle()
      await landing.idle()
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
  const inboxSocket = configuredValue(process.env[INBOX_VARIABLE])
  const stopSocket = process.env[INBOX_STOP_VARIABLE]
  const bundlePath = process.argv[1] ?? ""
  const inbox = inboxSocket === undefined ? undefined : createInboxNotifier(inboxSocket)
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
          inbox:
            inbox === undefined
              ? undefined
              : async (text, carried) => {
                  await inbox.notification({
                    content: text,
                    ...(carried === undefined ? {} : { carried }),
                  })
                },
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
      return mcpResult(await phaseHook.handle(request.params.arguments))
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
  const booting = new AbortController()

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
    attribute: (row) =>
      attributeModRow(row, {
        sessionId: identity.id,
        attribute: (arrived) => claude.attributeRow(arrived),
        messageOf: (token) => claude.attributedMessage(token),
        warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
        stopping: () => stopping,
      }),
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
    records?: ClaudeRecordRuntime,
  ): UserTurnRouter => {
    const options: ClaudeUserTurnRouterOptions = {
      commandWaitingMs,
      dispatch: (ms) => userTurnDispatchClient(identity, configFile, ms),
      effortPicked: (effort) => agentStream?.pickedEffort(effort),
      refreshSettings: () => agentStream?.refresh(),
      reply,
      session: claude,
      sessionId: () => identity.id,
      state,
      taken,
      ...(records === undefined ? {} : { records }),
      warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
      ...(inbox === undefined
        ? {}
        : {
            inbox: (input) => {
              void phaseHook?.news()
              return inbox.notification(input)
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
      const hostRecords = sessionHostRecords({
        served: identity.id,
        transcript: claudeRuntimeId,
        configDir: configuredValue(process.env["CLAUDE_CONFIG_DIR"]) ?? join(homedir(), ".claude"),
        requiresKeeper:
          pane?.launcherSaves === true ||
          configuredValue(process.env[CLAUDE_SAVE_SOCKET]) !== undefined,
        bridge: inbox,
      })
      const started = await startChannelSession({
        identity,
        connection,
        notifier,
        ...(hostRecords === undefined ? {} : { hostRecords }),
        claudeStop: {
          inboxSocket,
          stopSocket,
          ...(paneInput === undefined ? {} : { tmux: { pane: paneInput, mod: claude } }),
          ...(phaseHook === undefined ? {} : { bridgeSettled: phaseHook.bridgeStopSettled }),
        },
        capabilities,
        router,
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

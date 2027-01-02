import { existsSync, type Stats, unwatchFile, watchFile } from "node:fs"
import { type FileHandle, open, rm, stat } from "node:fs/promises"
import { homedir } from "node:os"
import { join } from "node:path"
import { setTimeout as delay, setImmediate as nextTurn } from "node:timers/promises"
import {
  AGENT_STREAM_LIMITS,
  DELIVERY_CAPABILITIES,
  DELIVERY_DUPLICATE_WINDOW_MS,
  type DeliveryCapability,
  type LegacyAgentSubject,
  LISTENER_CALL_TIMEOUT_MS,
  legacyAgentSubject,
  MOVED_ACCEPTED_SEND_REPLY,
  normalizeSubscriptionTopic,
  ROLE_TOPIC_PREFIX,
  roleClaimKey,
  type TranscriptSources,
  topicForms,
  zodSchemaApi,
} from "@legion/contracts"
import { ENVOY_PRESENCE_PROTOCOL } from "@legion/contracts/envoy-native"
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
  type PullRequestCardHandoff,
  postDeliveryReply,
  type RenderInboundResult,
  renderInbound,
  renderWithWholeBody,
  senderLabel,
} from "@legion/envoy-client/delivery"
import {
  closeReplayedRemoval,
  createDeliveryLedger,
  type DeliveryLedger,
  envoyNoticeText,
  FOLLOW_NOT_SAVED,
  failureNoticeFields,
  releasedOnResume,
} from "@legion/envoy-client/delivery-ledger"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import {
  DISPATCH_IN_PROCESS_DEADLINE_MS,
  DispatchClient,
  type DispatchClientOptions,
  DispatchWriteLandedError,
} from "@legion/envoy-client/dispatch-http"
import { sessionDirectory as dispatchSessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state"
import {
  type PathServers,
  REGISTRATION_SETTLE_MS,
  SHUTDOWN_SETTLE_MS,
} from "@legion/envoy-client/envoy-settings"
import { LoggableError, messageFor, natsFailureReason } from "@legion/envoy-client/errors"
import {
  type FollowTool,
  followRefusal,
  NO_LONGER_LISTED,
  RefusedFollows,
  type SubscribeAnswer,
  subscribeAnswer,
  type UnsubscribeAnswer,
  unsubscribeAnswer,
} from "@legion/envoy-client/host/follow-answers"
import { FollowedTopics, noLongerFollowed } from "@legion/envoy-client/host/followed-topics"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { heldMessagesOfSessions } from "@legion/envoy-client/host/held-messages"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { type NativeBuild, nativeWayServers } from "@legion/envoy-client/host/native-build"
import { createStoreHold } from "@legion/envoy-client/host/record-delivery"
import type { Binding, HostRead, RecordView } from "@legion/envoy-client/host/records"
import { wasNative } from "@legion/envoy-client/host/records-native"
import {
  type RecordsOutage,
  recordsOutage,
  type StatusLine,
} from "@legion/envoy-client/host/records-outage"
import {
  createRemovals,
  createRoleHandBacks,
  createTopicTurns,
  type RemovalHost,
  type Removals,
  removalRequest,
  removeTopics,
  savedRemovals,
  type TakeFollows,
  type UnfollowAnswer,
  unfollowRefusal,
} from "@legion/envoy-client/host/removals"
import {
  closeRestoration,
  type PullRequestFollowToRestore,
  pullRequestCloseShown,
  pullRequestFollowProtected,
  pullRequestReopenSeen,
  retryUnsavedPullRequestRemoval,
} from "@legion/envoy-client/host/saved-card"
import {
  ASKED_FILE_VAR,
  savedFollows,
  takeFollowsOfEnvoyAgent,
} from "@legion/envoy-client/host/saved-follows"
import { createSessionInbox, type InboxEntry } from "@legion/envoy-client/host/session-inbox"
import { type OpenRecord, SkippedChecksCard } from "@legion/envoy-client/host/session-mail-host"
import {
  answeredByListener,
  unlistedWishes,
  wishesOnRelay,
} from "@legion/envoy-client/host/session-mail-news"
import type { RoleClaimAnswer, SessionRegistry } from "@legion/envoy-client/host/session-registry"
import { noPathYet, relayAlone } from "@legion/envoy-client/host/transport-path"
import {
  inboundUnavailableNoticeText,
  UNREACHED_RETRY_TEXT,
} from "@legion/envoy-client/inbound-outage"
import type { RelayOutage } from "@legion/envoy-client/listener-relay"
import { lostAnswerNotice } from "@legion/envoy-client/lost-answer"
import { machineID, machineLabel } from "@legion/envoy-client/machine"
import {
  pullRequestMemoryOf,
  pullRequestReopenKey,
  reopenedAfterClose,
  restorePullRequestChecksEvidence,
} from "@legion/envoy-client/pull-request-view"
import {
  type RegistrationLane,
  type RegistrationSend,
  registrationLane,
  settledWithin,
} from "@legion/envoy-client/registration-lane"
import {
  RegistrationStoppingError,
  refusedTopicsNoticeText,
  registerWithRelay,
} from "@legion/envoy-client/relay-registration"
import { ServerClock } from "@legion/envoy-client/server-clock"
import {
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionSettings,
} from "@legion/envoy-client/session-settings"
import {
  type CommandScope,
  createCommandScope,
  isCommandBody,
  type ShellHostAdapter,
} from "@legion/envoy-client/shell-host"
import { postSlackReply } from "@legion/envoy-client/slack-post"
import {
  controllerNoticeRole,
  namedShortRegistryRemovals,
  reachesPrivateStreamSubject,
  refusingEmptyTopics,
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
  heldRoleText,
  keyTakenDetails,
  keyTakenText,
  lostRoleText,
  publishConfirmationText,
  publishResultDetails,
  sendConfirmationText,
  sessionsOnMachine,
  type ToolArgumentsByOperation,
  type ToolSpec,
  toMessageMetadata,
  withSpelledExpectsReply,
} from "@legion/envoy-client/tool-contract"
import {
  createEnvoyClient,
  EnvoyApiError,
  type EnvoyClient,
  EnvoyUnreachedError,
  expandSubscriptionTopics,
  holderStateOf,
  isBusUnanswered,
  LATE_ROLE_CLAIM_MS,
  listenerRoleKey,
  listenerRoleName,
  mayActOnRoleRecord,
  mergeInterestSources,
  newClientInstanceID,
  roleClaimMayLand,
  roleHeldBy,
  type SetRoleInput,
  type SetRoleResult,
  type SubscribeResult,
  UNNAMED_HOLDER,
  withoutCredentialOncePerSession,
  withPullRequestFollowBases,
} from "@legion/envoy-client/transport"
import { isUserTurnCandidate, TakeUnansweredError } from "@legion/pi-shared/accept-user-turn"
import {
  handledAttemptKey,
  isTargetedPost,
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn"
import { findPushedBranchHead, paneHandoffReport } from "@legion/pi-shared/handoff-record"
import {
  replayPendingTaskReports,
  taskReportWaitPublisher,
} from "@legion/pi-shared/legion-phase-ops"
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping"
import {
  CLAUDE_STOP_NOT_KNOWN,
  returnsLog,
  StopUnreadError,
  type UntoldWithdrawalsHost,
  untoldStops,
  untoldWithdrawals,
} from "@legion/pi-shared/stop-told"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { connect } from "@nats-io/transport-node"
import { z } from "zod"
import {
  MOD_PLUGIN_NAME,
  type ModContentBlock,
  type ModEvent,
  type ModSessionEndReason,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "../hooks/mod-protocol"
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
}
import { CARD_HEAD, pluginWords } from "./agent-stream-claude"
import { type AgentStreamRunner, startAgentStream } from "./agent-stream-runner"
import { rememberBoundedEntry } from "./bounded-set"
import type { CameBy } from "./came-by-move"
import {
  admittingMoves,
  type ChannelInbound,
  channelReopener,
  closeUnstartedConnection,
  dialChannelInbound,
  type ReopenConnection,
  type ReopenedConnection,
  START_STOPPING,
  sessionAdmission,
} from "./channel-connection"
import { payloadShownAsTextLine } from "./channel-inbox"
import {
  type ChannelConnection,
  type ChannelTopicSubscription,
  type ChannelTopics,
  createChannelTopics,
  deliveryIdentity,
  relayDeliveryKey,
} from "./channel-topics"
import { conversationHolds, rowReachesDisk } from "./claude-conversation"
import { createClaudeHostRecords } from "./claude-host-records"
import {
  CLAUDE_SAVE_SOCKET,
  type ClaudeKeeper,
  createClaudeKeeper,
  watchKeeperOwner,
} from "./claude-keeper"
import { claudeMailHarness } from "./claude-mail-harness"
import {
  type ActiveDelivery,
  answerNotice,
  type ClaudeRecordDelivery,
  type ClaudeRecordRuntime,
  type ClaudeRecordRuntimeOptions,
  claudeRecordLifetime,
  claudeRecordTurnState,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
  type DeliveryRecords,
  DeliveryVisitEndedError,
  moveOwedCards,
  recordClaudeGap,
  untilAborted,
} from "./claude-record-delivery"
import {
  claudeRecordReplay,
  claudeRecordStateWriter,
  type RestoredFollows,
  takeOverClaudeRecords,
} from "./claude-record-takeover"
import {
  type ClaudeSessionEnvironment,
  claudeHostRecordsFile,
  claudeProjectDirectory,
  claudeSessionId,
  configuredValue,
  findClaudeTranscript,
  pluginDataDirectory,
  transcriptSessionId,
} from "./claude-session"
import { bridgeSupportsStop, type ClaudeStopHost, createClaudeStop } from "./claude-stop"
import { claudeTimelineRow } from "./claude-transcript-events"
import { claudeTranscriptSources } from "./claude-transcript-sources"
import { processStartedAt } from "./codex/codex-process-reads"
import { CommandAtWorkError, commandStarters } from "./command-starters"
import { inboundOffChannelSession, serveEnvoyOff } from "./envoy-off"
import type { HostFileSteps } from "./host-file-records"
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
  type InboxCapabilities,
  trackPaneCards,
} from "./legion-inbox"
import {
  createPhaseHookEndpoint,
  PHASE_HOOK_TOOL_NAME,
  paneReminderLog,
  phaseHookToolDefinition,
  phaseStallFile,
} from "./legion-phase-hook"
import { ROLE_CLAIM_WAIT_MS, refuseLegionRoleMove } from "./legion-role-claim"
import {
  answerLegionTool,
  LEGION_TOOL_NAME,
  type LegionToolRuntime,
  legionToolDefinition,
} from "./legion-tool"
import { type ModLink, ModRequestNotSentError, startModLink } from "./mod-link"
import { type MessageEnd, type ModSession, type ModStopSession, modSession } from "./mod-session"
import {
  createNativeChannel,
  type NativeChannel,
  type NativeChannelHost,
  type NativeSessionOptions,
  noPathRegistry,
} from "./native-channel"
import { nativeDial } from "./native-dial"
import { NO_CONNECTION } from "./native-stream"
import { acceptRefused, replyWarning } from "./recorded-user-turns"
import {
  type ReplayStateFile,
  type ReplayStateWriter,
  readReplayState,
  replayStateFile,
  replayStateWriter,
} from "./replay-state"
import { logRoleClaimWarnings } from "./role-claim-warnings"
import {
  type AskedRole,
  askedRoleFile,
  type LeftRole,
  leftRolesFile,
  leftSessionFile,
  pruneStaleSessionHandoffs,
  pruneStaleSessionRoles,
  type RoleRecord,
  readAskedRole,
  readForkedFrom,
  readLeftRoles,
  readLeftSession,
  readLeftSessions,
  readPersistedRole,
  readSessionHandoff,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  UnparseableRoleRecordError,
  writeLeftRoles,
  writePersistedRole,
} from "./session-identity"
import {
  pruneStaleSessionNotices,
  pruneStaleSessionTitles,
  readChosenTitleSync,
  sessionNoticeFile,
  sessionTitleFile,
  touchStateFile,
  writeSessionNotice,
} from "./session-state"
import { type SessionTitle, sessionTitle, tmuxPaneInput } from "./session-title"
import { createClaudeShellHostAdapter } from "./shell-adapter"
import { shorterInterval } from "./shorter-interval"
import { StartupDeferral } from "./startup-deferral"
import { gatedStderr } from "./stop-gates"
import { recordTakenMessage, type TakenMessage } from "./taken-messages"
import {
  type ClaudeUserTurnRouter,
  type ClaudeUserTurnRouterOptions,
  COMMAND_WAITING_MS,
  COMMAND_WAITING_VARIABLE,
  createUserTurnRouter,
  type PreparedUserTurn,
  pendingWrites,
  type TellSession,
  type UnrecordedTurnRouter,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "./user-turn-router"
import {
  markCommandStarted,
  pruneStaleSessionTurns,
  readUserTurnState,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "./user-turn-state"
import { inboundUnavailableWithTopics } from "./withheld-topics-outage"

const CHANNEL_INSTRUCTIONS =
  "Use Envoy tools to message sessions, subscribe to events or manage role claims. " +
  "For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
  "Load the `using-dispatch` skill for the workflow."
const encoder = new TextEncoder()
const HANDOFF_POLL_MS = 250
const STOP_ANSWERS_WAIT_MS = 3_000
const HANDOFF_FLUSH_TIMEOUT_MS = 10_000
const CLEARED_CARDS_MS = 5_000
const BRIDGE_OFFER_MS = 2_000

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

function undefinedOnUnparseable(error: unknown): undefined {
  if (error instanceof UnparseableRoleRecordError) return undefined
  throw error
}

const sameRole = (role: string, other: string | undefined): boolean =>
  other !== undefined && listenerRoleKey(role) === listenerRoleKey(other)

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

export function createChannelRouter(
  scope: CommandScope,
  adapter: ShellHostAdapter,
  options: Omit<ClaudeUserTurnRouterOptions, "shellCommand">,
): ClaudeUserTurnRouter {
  return createUserTurnRouter({
    ...options,
    shellCommand: (command, line, messageId, sessionId) =>
      scope.executeCommand(adapter, sessionId, command, line, { messageId }),
  })
}

interface ChannelNotificationOf<Block> {
  readonly content: string
  readonly eventId?: string
  readonly messageId?: string
  readonly dispatchMessageId?: string
  readonly identity?: HandledIdentity
  readonly blocks?: readonly Block[]
  readonly status?: true
  readonly startsTurn?: false
  readonly githubWithheld?: true
  readonly session?: string
  readonly line?: StatusLine
  readonly shell?: true
  readonly carried?: string
  readonly inputUuid?: string
  readonly repeats?: string
  readonly cameBy?: CameBy
  readonly cameFor?: string
  readonly mayWrite?: () => Promise<void>
  readonly shouldShowChecks?: PullRequestCardHandoff | undefined
}

export type ChannelNotification = ChannelNotificationOf<ModContentBlock>

export type DeliveryReceiptAnswer =
  | { readonly as: "row"; readonly uuid?: string }
  | { readonly as: "prompt" }

export type DeliveryReceipt = (
  answer: DeliveryReceiptAnswer,
  content: string,
  skipHint?: DurableScanPosition,
) => Promise<void>

export interface DurableScanPosition {
  readonly dev: number
  readonly ino: number
  readonly scannedBytes: number
}

export interface DurableScanResult {
  readonly answer?: DeliveryReceiptAnswer
  readonly definitive: boolean
  readonly position?: DurableScanPosition
}

export type FindDurableEvent = (eventId: string) => Promise<DurableScanResult>

export function terminalNotifier(
  claude: Pick<ModSession, "show" | "showStatus">,
  receipt?: DeliveryReceipt,
  findDurable?: FindDurableEvent,
): ChannelNotifier {
  return {
    notification: async (
      { content, blocks, eventId, dispatchMessageId, mayWrite, status, startsTurn, cameFor },
      _relayDeliveryKey,
      checkRecipient,
    ) => {
      if (status === true || startsTurn === false) {
        await claude.showStatus(content, eventId)
        return "taken"
      }
      let verified = false
      let skipHint: DurableScanPosition | undefined
      if (eventId !== undefined && findDurable !== undefined) {
        const scan = await findDurable(eventId)
        checkRecipient?.()
        if (scan.answer !== undefined) return "taken"
        if (!scan.definitive) {
          throw new Error("durable scan inconclusive (I/O error); retry later")
        }
        verified = true
        skipHint = scan.position
      }
      const answer = await claude.show({
        content: blocks ?? [{ type: "text", text: content }],
        text: content,
        ...(eventId === undefined ? {} : { eventId }),
        ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
        ...(mayWrite === undefined ? {} : { mayWrite }),
        ...(verified ? { serverVerifiedAbsent: true as const } : {}),
        ...(cameFor === undefined ? {} : { sessionId: cameFor }),
      })
      const { end } = answer
      if (receipt === undefined) return end === undefined ? "taken" : { settlement: end }
      if (end === undefined) return { taken: "taken", receipt: receipt(answer, content, skipHint) }
      let isLetGo = false
      return {
        settlement: end.then((as) => {
          isLetGo = as === "let go"
          return as
        }),
        receipt: async () => {
          if (!isLetGo) await receipt({ as: "row" }, content, skipHint)
        },
      }
    },
  }
}

const RECEIPT_POLL_MS = 50
const RECEIPT_TIMEOUT_MS = 5 * 60 * 1000

function fieldContainsText(field: unknown, text: string): boolean {
  if (typeof field === "string") return field.includes(text)
  if (!Array.isArray(field)) return false
  for (const block of field) {
    if (typeof block === "string" && block.includes(text)) return true
    if (typeof block !== "object" || block === null) continue
    if ("text" in block && typeof block.text === "string" && block.text.includes(text)) return true
    if ("content" in block && typeof block.content === "string" && block.content.includes(text))
      return true
  }
  return false
}

function fieldHoldsCard(field: unknown, text: string, head: string): boolean {
  const blocks: unknown[] = Array.isArray(field) ? field : [field]
  return blocks.some((block) => {
    const words =
      typeof block === "object" && block !== null && "text" in block ? block.text : block
    return typeof words === "string" && pluginWords(words).startsWith(head) && words.includes(text)
  })
}

function receiptEntryMatch(
  data: Record<string, unknown>,
  sessionId: string,
  answer: DeliveryReceiptAnswer,
  content: string,
): boolean {
  const timeline = deliveredRow(data, sessionId)
  if (timeline === undefined) return false
  if (answer.as === "row") {
    return (
      (answer.uuid === undefined || timeline.uuid === answer.uuid) &&
      pluginDeliveryContainsText(data, content)
    )
  }
  return timeline.type === "user" && pluginDeliveryContainsText(data, content)
}

function pluginRowWords(data: Record<string, unknown>): string | undefined {
  const { origin, message } = data
  if (typeof origin !== "object" || origin === null) return undefined
  const { kind, name, asUser } = origin as Record<string, unknown>
  if (kind !== "plugin" || name !== MOD_PLUGIN_NAME || asUser === true) return undefined
  if (typeof message !== "object" || message === null || !("content" in message)) return undefined
  const { content } = message
  const text = Array.isArray(content) ? content[0]?.text : content
  return typeof text === "string" ? pluginWords(text) : undefined
}

function deliveredRow(
  data: Record<string, unknown>,
  sessionId: string,
): ReturnType<typeof claudeTimelineRow> {
  const { type } = data
  if (type !== "attachment" && type !== "user") return undefined
  if (data["isCompactSummary"] === true) return undefined
  if (data["isMeta"] === true && pluginRowWords(data) === undefined) return undefined
  const timeline = claudeTimelineRow(data, sessionId)
  return timeline?.compaction === undefined ? timeline : undefined
}

function pluginDeliveryContainsText(
  data: Record<string, unknown>,
  text: string,
  head = text,
): boolean {
  const words = pluginRowWords(data)
  if (words?.startsWith(head) && words.includes(text)) return true
  const attachment = data["attachment"]
  if (typeof attachment === "object" && attachment !== null) {
    const { content, heldContent } = attachment as Record<string, unknown>
    return fieldHoldsCard(content, text, head) || fieldHoldsCard(heldContent, text, head)
  }
  const pp = data["pluginPrompt"]
  if (typeof pp === "object" && pp !== null && "text" in pp) {
    const t = pp.text
    if (typeof t === "string" && t.includes(text)) return true
  }
  const rendered = data["rendered"]
  if (Array.isArray(rendered)) {
    for (const item of rendered) {
      if (typeof item === "object" && item !== null && "content" in item) {
        if (fieldContainsText(item.content, text)) return true
      }
    }
  }
  return false
}

function parseLine(line: string): Record<string, unknown> | undefined {
  try {
    const v: unknown = JSON.parse(line)
    return typeof v === "object" && v !== null && !Array.isArray(v)
      ? (v as Record<string, unknown>)
      : undefined
  } catch {
    return undefined
  }
}

async function readChunk(handle: FileHandle, offset: number, size: number): Promise<Buffer> {
  const buffer = Buffer.allocUnsafe(size)
  let used = 0
  while (used < size) {
    const { bytesRead } = await handle.read(buffer, used, size - used, offset + used)
    if (bytesRead === 0) break
    used += bytesRead
  }
  return buffer.subarray(0, used)
}

type ScanResult = "found" | "replaced" | "truncated"

async function scanTranscript(
  path: string,
  sessionId: string,
  answer: DeliveryReceiptAnswer,
  content: string,
  signal: AbortSignal,
  skipPosition?: DurableScanPosition,
): Promise<ScanResult> {
  const handle = await open(path, "r")
  try {
    const baseline = await handle.stat()
    let offset = 0
    if (
      skipPosition !== undefined &&
      baseline.dev === skipPosition.dev &&
      baseline.ino === skipPosition.ino &&
      skipPosition.scannedBytes <= baseline.size
    ) {
      offset = skipPosition.scannedBytes
    }
    const decoder = new TextDecoder("utf-8", { fatal: false, ignoreBOM: true })
    let partial = ""

    const scanChunk = (raw: Buffer, final: boolean): boolean => {
      const decoded = decoder.decode(raw, { stream: !final })
      const text = partial + decoded
      partial = ""
      let from = 0
      for (;;) {
        const nl = text.indexOf("\n", from)
        if (nl === -1) {
          partial = text.slice(from)
          return false
        }
        if (nl > from) {
          const data = parseLine(text.slice(from, nl))
          if (data !== undefined && receiptEntryMatch(data, sessionId, answer, content)) return true
        }
        from = nl + 1
      }
    }

    while (offset < baseline.size) {
      signal.throwIfAborted()
      const chunk = await readChunk(handle, offset, Math.min(256 * 1024, baseline.size - offset))
      if (chunk.length === 0) break
      if (scanChunk(chunk, offset + chunk.length >= baseline.size)) {
        signal.throwIfAborted()
        return "found"
      }
      offset += chunk.length
    }

    for (;;) {
      signal.throwIfAborted()
      const current = await handle.stat().catch(() => undefined)
      if (current === undefined) return "replaced"
      if (current.dev !== baseline.dev || current.ino !== baseline.ino) return "replaced"
      const pathStat = await stat(path).catch(() => undefined)
      if (
        pathStat === undefined ||
        pathStat.dev !== baseline.dev ||
        pathStat.ino !== baseline.ino
      ) {
        return "replaced"
      }
      if (current.size < offset) {
        return "truncated"
      }
      if (current.size > offset) {
        const chunk = await readChunk(handle, offset, Math.min(256 * 1024, current.size - offset))
        if (chunk.length > 0) {
          if (scanChunk(chunk, false)) {
            signal.throwIfAborted()
            return "found"
          }
          offset += chunk.length
          continue
        }
      }
      await delay(RECEIPT_POLL_MS, undefined, { signal })
    }
  } finally {
    await handle.close()
  }
}

export class ReceiptTimeoutError extends Error {
  constructor() {
    super("delivery receipt timed out waiting for transcript row")
    this.name = "ReceiptTimeoutError"
  }
}

export function claudeDeliveryReceipt(
  configDir: string,
  sessionId: string,
  signal: AbortSignal,
  timeoutMs = RECEIPT_TIMEOUT_MS,
): DeliveryReceipt {
  let cachedPath: string | undefined
  return async (answer, content, skipHint) => {
    const timeoutCtrl = new AbortController()
    const timer = setTimeout(() => timeoutCtrl.abort(), timeoutMs)
    const onParentAbort = (): void => timeoutCtrl.abort()
    signal.addEventListener("abort", onParentAbort, { once: true })
    const receiptSignal = timeoutCtrl.signal

    try {
      let firstPosition = skipHint
      for (;;) {
        signal.throwIfAborted()
        if (receiptSignal.aborted) throw new ReceiptTimeoutError()

        const path = cachedPath ?? (await findClaudeTranscript(configDir, sessionId))
        if (path !== undefined) {
          cachedPath = path
          const result = await scanTranscript(
            path,
            sessionId,
            answer,
            content,
            receiptSignal,
            firstPosition,
          )
          firstPosition = undefined
          if (result === "found") return
        }
        cachedPath = undefined
        await delay(RECEIPT_POLL_MS, undefined, { signal: receiptSignal })
      }
    } catch (err) {
      if (
        !signal.aborted &&
        receiptSignal.aborted &&
        err instanceof Error &&
        err.name === "AbortError"
      ) {
        throw new ReceiptTimeoutError()
      }
      throw err
    } finally {
      clearTimeout(timer)
      signal.removeEventListener("abort", onParentAbort)
    }
  }
}

async function findDurableEventInTranscript(
  path: string,
  sessionId: string,
  eventId: string,
): Promise<DurableScanResult> {
  const needle = `\n  id: ${eventId}\n`
  let handle: FileHandle
  try {
    handle = await open(path, "r")
  } catch (err: unknown) {
    const code =
      typeof err === "object" && err !== null && "code" in err
        ? (err as NodeJS.ErrnoException).code
        : undefined
    return { definitive: code === "ENOENT" || code === "ENOTDIR" }
  }
  try {
    const st = await handle.stat()
    const { size, dev, ino } = st
    if (size === 0) {
      return { definitive: true, position: { dev, ino, scannedBytes: 0 } }
    }
    let offset = 0
    let partial = ""
    let lastLineEnd = 0
    const decoder = new TextDecoder("utf-8", { fatal: false, ignoreBOM: true })
    while (offset < size) {
      const chunk = await readChunk(handle, offset, Math.min(256 * 1024, size - offset))
      if (chunk.length === 0) break
      const lastNl = chunk.lastIndexOf(0x0a)
      if (lastNl !== -1) lastLineEnd = offset + lastNl + 1
      const decoded = decoder.decode(chunk, { stream: offset + chunk.length < size })
      const text = partial + decoded
      partial = ""
      let from = 0
      for (;;) {
        const nl = text.indexOf("\n", from)
        if (nl === -1) {
          partial = text.slice(from)
          break
        }
        if (nl > from) {
          const line = text.slice(from, nl)
          if (line.includes(eventId)) {
            const data = parseLine(line)
            if (data !== undefined) {
              const timeline = deliveredRow(data, sessionId)
              if (
                timeline !== undefined &&
                pluginDeliveryContainsText(data, needle, CARD_HEAD) &&
                (await conversationHolds(path, sessionId, new Set([timeline.uuid])))
              ) {
                const answer: DeliveryReceiptAnswer =
                  timeline.type === "user" ? { as: "prompt" } : { as: "row", uuid: timeline.uuid }
                return {
                  answer,
                  definitive: true,
                  position: { dev, ino, scannedBytes: lastLineEnd },
                }
              }
            }
          }
        }
        from = nl + 1
      }
      offset += chunk.length
    }
    return {
      definitive: true,
      position: { dev, ino, scannedBytes: lastLineEnd > 0 ? lastLineEnd : size },
    }
  } finally {
    await handle.close()
  }
}

export function claudeFindDurableEvent(configDir: string, sessionId: string): FindDurableEvent {
  let cachedPath: string | undefined
  return async (eventId) => {
    const path = cachedPath ?? (await findClaudeTranscript(configDir, sessionId))
    if (path === undefined) return { definitive: true }
    cachedPath = path
    const result = await findDurableEventInTranscript(path, sessionId, eventId)
    if (result.answer !== undefined) return result
    if (!result.definitive) return result
    cachedPath = undefined
    const fresh = await findClaudeTranscript(configDir, sessionId)
    if (fresh === undefined || fresh === path) return result
    cachedPath = fresh
    return findDurableEventInTranscript(fresh, sessionId, eventId)
  }
}

export async function claudeConversationHolds(
  configDir: string,
  sessionId: string,
  rows: readonly string[],
): Promise<boolean> {
  if (rows.length === 0) return false
  const path = await findClaudeTranscript(configDir, sessionId, true)
  return path !== undefined && (await conversationHolds(path, sessionId, new Set(rows)))
}

const SENT_ROW_MS = 30_000

export async function claudeRowOnDisk(
  configDir: string,
  sessionId: string,
  rows: readonly string[],
  timeoutMs = SENT_ROW_MS,
): Promise<void> {
  try {
    const find = () => findClaudeTranscript(configDir, sessionId)
    if (rows.length === 0 || (await rowReachesDisk(find, rows, timeoutMs))) return
    process.stderr.write(
      `envoy-channel: the transcript of ${sessionId} does not hold a person's message ${timeoutMs / 1000} s after a request carried it; Envoy is answered done\n`,
    )
  } catch (error) {
    process.stderr.write(
      `envoy-channel: could not read whether the transcript of ${sessionId} holds a message — ${messageFor(error)}\n`,
    )
  }
}

function notifierPerSession(
  sessionId: () => string,
  notifierOf: (sessionId: string) => ChannelNotifier,
): ChannelNotifier {
  let served = { sessionId: sessionId(), notifier: notifierOf(sessionId()) }
  return {
    ...served.notifier,
    notification(message, relayDeliveryKey, checkRecipient) {
      const current = sessionId()
      if (served.sessionId !== current) {
        served = { sessionId: current, notifier: notifierOf(current) }
      }
      return served.notifier.notification(message, relayDeliveryKey, checkRecipient)
    },
  }
}

export function claudeNotifier(
  claude: Pick<ModSession, "show" | "showStatus">,
  receipt?: DeliveryReceipt,
  findDurable?: FindDurableEvent,
  pane?: ChannelNotifier,
): ChannelNotifier {
  const terminal = terminalNotifier(claude, receipt, findDurable)
  if (pane === undefined) return { ...terminal, note: (content) => claude.showStatus(content) }
  const card = pane.card?.bind(pane)
  return {
    ...pane,
    notification: (item, key, check) =>
      item.startsTurn === false
        ? terminal.notification(item, key, check)
        : pane.notification(item, key, check),
    ...(card === undefined
      ? {}
      : {
          card: async (item, key) =>
            item.startsTurn === false
              ? ((await terminal.notification(item, key)) ?? undefined)
              : card(item, key),
        }),
  }
}

export function claudeSessionNotifier(options: {
  readonly claude: Pick<ModSession, "show" | "showStatus">
  readonly configDir: string
  readonly environment: ClaudeSessionEnvironment
  readonly pane?: ChannelNotifier | undefined
  readonly sessionId: () => string
  readonly signal: AbortSignal
}): ChannelNotifier {
  const { claude, configDir, environment, pane, sessionId, signal } = options
  return notifierPerSession(sessionId, (served) => {
    const transcript = transcriptSessionId(served, environment)
    return claudeNotifier(
      claude,
      claudeDeliveryReceipt(configDir, transcript, signal),
      claudeFindDurableEvent(configDir, transcript),
      pane,
    )
  })
}

export interface ChannelWithdrawal {
  readonly outcome: "withdrawn"
  readonly reason: string
}

export interface TakenWithReceipt {
  readonly taken: "taken"
  readonly receipt: Promise<void>
}

export interface WaitingMessage {
  readonly settlement: Promise<MessageEnd>
  readonly receipt?: () => Promise<void>
}

export type ChannelNotificationOutcome =
  | "taken"
  | TakenWithReceipt
  | WaitingMessage
  | ChannelWithdrawal
  | { readonly outcome: "not-known"; readonly reason: string }
  | { readonly outcome: "repeat-pending"; readonly reason: string; readonly inputUuid: string }

interface ChannelNotifierOf<Notification> {
  readonly checksAtHandoff?: true
  retentionGap?(
    sessionId: string,
    eventId: string,
    content: string,
    shown: () => void,
  ): Promise<void>
  notification(
    notification: Notification,
    relayDeliveryKey?: string,
    checkRecipient?: () => void,
  ): Promise<ChannelNotificationOutcome> | Promise<void>
  card?(
    notification: Notification,
    relayDeliveryKey?: string,
  ): Promise<ChannelNotificationOutcome | undefined>
  note?(content: string): Promise<void> | undefined
}

export type ChannelNotifier = ChannelNotifierOf<ChannelNotification>

export type RoleRegainReason = "reclaimed" | "reregistered"
export type RoleRegainHook = (role: string, reason: RoleRegainReason) => Promise<void>

type RelaySettlement = "done" | "nak"
type ReplyOnClose = () => Promise<RelaySettlement>
type ChannelDeliveryResult =
  | ChannelDeliveryOutcome
  | {
      readonly settlement: Promise<RelaySettlement | ChannelDeliveryOutcome>
      readonly waits?: true
      readonly receipt?: () => Promise<void>
    }
  | { readonly receipt: Promise<void> }
type PreparedChannelHandoffOf<Handoff> =
  | { readonly handoff: Handoff }
  | { readonly settle: ReplyOnClose }
type PreparedChannelHandoff = PreparedChannelHandoffOf<PreparedUserTurn["handoff"]>

interface UserTurnRouting {
  readonly router: UnrecordedTurnRouter
  readonly state: UserTurnState
}

interface RecordedTurnRouting {
  readonly router: UserTurnRouter
  readonly state: UserTurnState
}

interface ChannelDeliveryLifetime {
  readonly isOpen: () => boolean
  readonly isWanted?: () => Promise<boolean>
  readonly started: () => void
  readonly notWritten?: () => void
  readonly replyOnClose: (reply: ReplyOnClose) => void
}

type ChannelReply = (
  target: DispatchDelivery,
  result: DeliveryReplyArgs,
  recipient: string,
  client?: DispatchClientOptions,
) => Promise<void>

export interface ChannelDelivery {
  enqueue(
    input: ChannelDeliveryFrame,
    lifetime: ChannelDeliveryLifetime,
  ): Promise<ChannelDeliveryResult>
  inbox(): readonly InboxEntry[]
}

interface ChannelDeliveryFrame {
  readonly subject: string
  readonly raw: string
  readonly late?: boolean
  readonly frame?: ConsumerFrame
  readonly deliveryKey?: string | undefined
  readonly reoffered?: string | undefined
}

type ChannelDeliveryOutcome = boolean | "withdrawn" | "refused" | "passed over"

interface ChannelWaitingMark {
  ids?(): Promise<readonly string[]>
  noteRefused?(): void
  finish(
    stopped: readonly string[] | undefined,
    withdrawnInputs?: readonly string[] | undefined,
  ): readonly string[]
}

export interface ChannelDeliveryPath extends ChannelDelivery {
  markWaitingPersonMessages(): ChannelWaitingMark
  notice(
    content: string,
    addressed?: string,
    identity?: HandledIdentity,
    session?: string,
  ): Promise<void>
  status(content: string, context?: string | StatusLine, gap?: boolean): Promise<void>
}

interface ChannelTurnStop {
  readonly capability:
    | { readonly stoppable: true; readonly path: "bridge" | "tmux" }
    | { readonly stoppable: false; readonly reason: string }
  stopTurn(
    turn: string,
  ): Promise<
    | { readonly outcome: "stopped"; readonly withdrawn: readonly string[] }
    | { readonly outcome: "nothing" }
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
    readonly delivery: { markWaitingPersonMessages(): ChannelWaitingMark }
    readonly sessionStderr: (line: string) => void
  }) => {
    readonly turnStopLifetime: AbortController | undefined
    readonly turnStop: ChannelTurnStop | undefined
  }
}

interface ChannelSessionOf<Event> {
  readonly delivery: ChannelDelivery
  readonly turnStop?: ChannelTurnStop
  ensureRegistered(): Promise<void>
  topics(): readonly string[]
  follow(topics: readonly string[]): Promise<SubscribeAnswer>
  unfollow(topics: readonly string[] | undefined): Promise<UnsubscribeAnswer>
  rememberRole(role: string, isWanted?: () => boolean, holderEpoch?: number): Promise<void>
  whileClaiming<Answer>(
    role: string,
    claim: (released?: string) => Promise<Answer>,
    sessionID?: string,
  ): Promise<Answer>
  role(): "held" | "none" | "not known"
  stopping(): boolean
  registry?(): SessionRegistry
  onRoleRegained(hook: RoleRegainHook): void
  capabilitiesChanged(): void
  observe(event: Event): void
  messageOf(row: string): string | undefined
  shutdown(retainRegistration?: () => Promise<boolean>): Promise<void>
}

export type ChannelSession = ChannelSessionOf<ModEvent>

export type OpenHostRecords = (input: {
  readonly binding: Binding
  readonly listenerTopics: () => Promise<readonly string[] | undefined>
  readonly steps: HostFileSteps
}) => Promise<HostRead<{ readonly records: DeliveryRecords; readonly view: RecordView }>>

interface ClaudeRecordsConfig {
  readonly configDir: string
  readonly claudeStartedAt?: number
  readonly requiresKeeper: boolean
  readonly keeper?: ClaudeKeeper
  readonly ready?: () => Promise<void>
}

interface ChannelSessionOptionsOf<Notification, Title> {
  readonly identity: SessionIdentity
  readonly connection: ChannelConnection
  readonly notifier: ChannelNotifierOf<Notification>
  readonly capabilities: () => readonly DeliveryCapability[]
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
  readonly replaced?: () => void
  readonly reopen?: ReopenConnection
  readonly native?: NativeSessionOptions
  readonly startSignal?: AbortSignal
  readonly userAgent?: string
  readonly namesPath?: true
  readonly registrationSettleMs?: number
  readonly savesAtStopMs?: number
  readonly scheduleRetry?: (run: () => void, delayMs: number) => () => void
  readonly writePersistedRole?: typeof writePersistedRole
  readonly stateDirectory: string
  readonly clientInstanceID: string
  readonly handoffPid?: number
  readonly notesEveryMove?: boolean
  readonly title?: Title
  readonly stampTitle?: (sessionId: string, title: string) => void
  readonly pluginVersion: string
  readonly pluginName: string
  readonly githubWithheldViaNotifier?: boolean
  readonly transcriptSources: (session: string) => TranscriptSources
}

type BuildRouter<Router, Records extends readonly unknown[]> = (
  state: UserTurnState,
  reply: UserTurnRouterOptions["reply"],
  taken: UserTurnRouterOptions["taken"],
  tell: TellSession,
  ...records: Records
) => Router

type HostRecordsOptions =
  | {
      readonly hostRecords?: undefined
      readonly router?: BuildRouter<UnrecordedTurnRouter, []>
    }
  | {
      readonly hostRecords:
        | ClaudeRecordsConfig
        | {
            readonly open: OpenHostRecords
            readonly file: (sessionId: string) => string
            readonly isLost?: NonNullable<ClaudeRecordRuntimeOptions["isLost"]>
            readonly knowsTakes?: true
            readonly removalLoses?: string
            readonly leaves?: (
              previous: string,
              next: string,
              role: string | undefined,
            ) => Promise<void>
          }
      readonly router?: BuildRouter<UserTurnRouter, [records: ClaudeRecordRuntime]>
    }

type DispatchSessionOptions = ChannelSessionOptionsOf<ChannelNotification, SessionTitle> &
  HostRecordsOptions &
  Pick<ClaudeRecordRuntimeOptions, "clockOffset"> & { readonly askedFile?: string | undefined }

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
  return argumentsSchema(spec).parse(
    withSpelledExpectsReply(input),
  ) as ToolArgumentsByOperation[Operation]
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
  client?: DispatchClientOptions,
  namesPath = false,
): Promise<void> {
  const replySessionId = acceptingSessionId ?? identity.id
  const config = (
    await sessionDispatchSettings(configFile, process.env, {
      cwd: identity.directory,
      session: () => replySessionId,
      namesPath,
    })
  ).dispatch
  if (!config.enabled) throw new Error(config.error ?? config.notice)
  if (result.command_outcome !== undefined && replySessionId !== acceptingSessionId) {
    const { command_outcome: _, ...ordinaryReply } = result
    await postDeliveryReply(config, replySessionId, delivery, ordinaryReply, userAgent, client)
    return
  }
  await postDeliveryReply(config, replySessionId, delivery, result, userAgent, client)
}

export const DELIVERY_FAILED_LINE = "envoy-channel: a delivery failed — "

class ClosedRelayError extends Error {
  constructor() {
    super("the delivery's relay is closed")
  }
}

export async function userTurnDispatchClient(
  identity: Pick<SessionIdentity, "id" | "directory">,
  configFile: SessionConfigFile,
  ms: number,
): Promise<DispatchClient | undefined> {
  const active = activeDispatchSettings(
    (
      await sessionDispatchSettings(configFile, process.env, {
        cwd: identity.directory,
        session: identity.id,
        namesPath: true,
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
  readonly attempt: number
  readonly lifetime: ChannelDeliveryLifetime
  readonly result: PromiseWithResolvers<ChannelDeliveryResult>
  readonly overflow: PromiseWithResolvers<void>
  admission?: Promise<"refused" | undefined>
  admitted: boolean
  marks?: Set<Promise<void>>
  withdrawn: boolean
  full: boolean
}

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
  readonly unreadPersonMessages?: (timeoutMs: number) => Promise<readonly string[]>
  readonly stderr: (line: string) => void
  readonly stopping?: () => boolean
  readonly onDeferredGapDisplayed?: () => void
  readonly follows?: () => readonly string[]
  readonly askedFollows?: () => readonly string[]
  readonly followedAfter?: ((topic: string, at: number) => boolean) | undefined
  readonly recordPullRequest?: (
    rendered: RenderInboundResult,
    sessionID: string,
    shown: boolean,
  ) => Promise<void>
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

function dispatchCardFields(
  rendered: RenderInboundResult,
): Pick<ChannelNotification, "dispatchMessageId"> {
  const delivered = deliveredDispatchMessage(rendered)
  return delivered === undefined ? {} : { dispatchMessageId: delivered }
}

function installDeliveryQueue(input: ChannelDeliveryInput) {
  const inbox = createSessionInbox()
  const vars = newChannelDeliveryState()

  const queued = <T>(work: () => Promise<T>): Promise<T> => {
    const run = vars.tail.then(work)
    vars.tail = run.then(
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
    const isListed = inbox.deliveries().some(({ event_id }) => event_id === eventId)
    if (eventId !== undefined && isListed) return
    if (rendered.payloadShownAsText !== undefined) {
      input.stderr(payloadShownAsTextLine(eventId ?? "unknown", rendered.payloadShownAsText))
    }
    inbox.note(envelope, senderLabel(envelope))
  }

  const notification = (rendered: RenderInboundResult, content: string): ChannelNotification => {
    return {
      content,
      ...(rendered.startsTurn === false ? { startsTurn: false } : {}),
      ...(rendered.envelope?.event_id === undefined ? {} : { eventId: rendered.envelope.event_id }),
      ...dispatchCardFields(rendered),
    }
  }

  return {
    vars,
    inbox,
    queued,
    list,
    notification,
  }
}

const UNREAD_READ_MS = [1_000, 2_000, 4_000, 8_000, 16_000, 30_000] as const

const STOP_WITHDRAWN_IDS_MAX = 1_000

function rememberAttempt(
  remembered: Map<string, number>,
  id: string,
  attempt: number,
  max: number,
): void {
  const highest = Math.max(attempt, remembered.get(id) ?? attempt)
  remembered.delete(id)
  rememberBoundedEntry(remembered, id, highest, max)
}

function attemptAtMost(remembered: Map<string, number>, id: string, attempt: number): boolean {
  return attempt <= (remembered.get(id) ?? 0)
}

const UNREAD_UNANSWERED_REFUSAL =
  "Claude Code did not run this message: the session did not report its waiting messages for over a minute. Send it again to run it."

function installPersonQueue() {
  const waiting = new Set<WaitingPersonDelivery>()
  const reservations = new Set<WaitingPersonDelivery>()
  const stopHolds = new Set<Promise<void>>()
  const stopsInFlight = new Set<Promise<void>>()
  const namedByStops = new Map<string, number>()
  const withdrawnByStops = new Map<string, number>()
  const attempts = new Map<string, number>()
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
    withdrawnByStops,
    attempts,
    releaseSlot,
    whileQueued,
    turns,
  }
}

type PersonQueuePart = ReturnType<typeof installPersonQueue>

function installPersonReplies(input: ChannelDeliveryInput, scope: PersonQueuePart) {
  const { waiting, reservations, stopHolds, stopsInFlight, namedByStops, releaseSlot } = scope
  let readingUnread:
    | { readonly recipient: string; readonly promise: Promise<readonly string[]> }
    | undefined
  const readUnread = (
    recipient: string,
    timeoutMs: number,
    unread: (timeoutMs: number) => Promise<readonly string[]>,
  ): Promise<readonly string[]> => {
    if (readingUnread?.recipient === recipient) return readingUnread.promise
    const promise = unread(timeoutMs).finally(() => {
      if (readingUnread?.promise === promise) readingUnread = undefined
    })
    readingUnread = { recipient, promise }
    return promise
  }
  const unreadFor = async (
    entry: WaitingPersonDelivery,
    unread: (timeoutMs: number) => Promise<readonly string[]>,
  ): Promise<readonly string[] | "gone" | "unanswered"> => {
    const withdrawn = Promise.race([entry.result.promise, entry.overflow.promise]).then(
      () => "gone" as const,
      () => "gone" as const,
    )
    const gone = (): boolean => entry.withdrawn || entry.full || !entry.lifetime.isOpen()
    for (const timeoutMs of UNREAD_READ_MS) {
      const began = Date.now()
      const read = await Promise.race([
        readUnread(entry.recipient, timeoutMs, unread).then(
          (ids) => ({ ids }),
          () => undefined,
        ),
        withdrawn,
      ])
      if (read === "gone" || gone()) return "gone"
      if (read !== undefined) return read.ids
      const wait = Promise.withResolvers<undefined>()
      setTimeout(wait.resolve, Math.max(0, began + timeoutMs - Date.now())).unref()
      if ((await Promise.race([wait.promise, withdrawn])) === "gone" || gone()) return "gone"
    }
    return "unanswered"
  }
  const afterStops = async (entry: WaitingPersonDelivery): Promise<void> => {
    while (!entry.withdrawn && (entry.marks?.size ?? 0) > 0) {
      await Promise.race(entry.marks ?? [])
    }
  }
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
    if (attemptAtMost(namedByStops, delivery.id, delivery.attempt)) return "withdrawn"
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
    unread: (timeoutMs: number) => Promise<readonly string[]>,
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
    const unreadIds = await unreadFor(entry, unread)
    if (unreadIds === "gone" && !entry.full) return undefined
    await afterStops(entry)
    if (entry.withdrawn || !entry.lifetime.isOpen()) return undefined
    if (entry.full) {
      waiting.delete(entry)
      releaseSlot(entry)
      entry.lifetime.started()
      input.stderr(
        `envoy-channel: refusing message ${entry.messageId}: a Stop withdrew ${WITHDRAWABLE_MESSAGE_LIMIT} messages and can name no more\n`,
      )
      return await refuseFull(delivery, entry.recipient)
    }
    if (unreadIds === "gone") return undefined
    if (unreadIds === "unanswered") {
      waiting.delete(entry)
      releaseSlot(entry)
      entry.lifetime.started()
      input.stderr(
        `envoy-channel: refusing message ${entry.messageId}: the session did not report its waiting messages in ${UNREAD_READ_MS.length} reads\n`,
      )
      return await refuse(
        delivery,
        entry.recipient,
        "state-read refusal",
        UNREAD_UNANSWERED_REFUSAL,
      )
    }
    for (const id of unreadIds) held.add(id)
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
    passOverLateBtw,
    refuseFull,
    bridgeWithdrew,
    admitTerminal,
    movedReply,
    settleReturnedCommand,
  }
}

type PersonRepliesPart = ReturnType<typeof installPersonReplies>

interface MalformedDeliveryContext {
  readonly input: Pick<ChannelDeliveryInput, "reply" | "stderr">
  readonly vars: Readonly<ChannelDeliveryState>
  readonly rendered: RenderInboundResult
  readonly lifetime: ChannelDeliveryLifetime
  readonly recipient: string
}

function refuseMalformedDelivery(context: MalformedDeliveryContext): Promise<boolean> | undefined {
  const { input, vars, rendered, lifetime, recipient } = context
  if (rendered.rejectedDelivery !== undefined) {
    const rejected = rendered.rejectedDelivery
    input.stderr(`envoy-channel: rejecting malformed Dispatch targeted delivery ${rejected.id}\n`)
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
    return vars.tail.then(() => false)
  }
  return undefined
}

type PersonDeliveryContext = Pick<
  PersonQueuePart,
  | "waiting"
  | "reservations"
  | "withdrawnByStops"
  | "attempts"
  | "releaseSlot"
  | "whileQueued"
  | "turns"
> &
  Pick<
    PersonRepliesPart,
    "refuseFull" | "admitTerminal" | "movedReply" | "settleReturnedCommand"
  > & {
    readonly input: Pick<
      ChannelDeliveryInput,
      "routing" | "bridgeQueue" | "unreadPersonMessages" | "stderr"
    >
    readonly rendered: RenderInboundResult
    readonly lifetime: ChannelDeliveryLifetime
    readonly recipient: string
    readonly frame: ConsumerFrame | undefined
    readonly checkRecipient: () => void
  }

type StartedPersonDelivery =
  | { readonly early: Promise<"refused" | "withdrawn"> }
  | {
      readonly entry: WaitingPersonDelivery | undefined
      readonly prepared: Promise<PreparedChannelHandoff | undefined> | undefined
      readonly startHandoff: () => void
      readonly guardWrite: <T>(write: () => Promise<T>) => Promise<T | "withdrawn">
    }

function startPersonDelivery(context: PersonDeliveryContext): StartedPersonDelivery {
  const {
    input,
    turns,
    waiting,
    reservations,
    withdrawnByStops,
    attempts,
    releaseSlot,
    whileQueued,
    refuseFull,
    admitTerminal,
    movedReply,
    settleReturnedCommand,
    rendered,
    lifetime,
    recipient,
    frame,
    checkRecipient,
  } = context
  const routing = rendered.delivery === undefined ? undefined : input.routing?.()
  const candidate =
    input.bridgeQueue === true || input.unreadPersonMessages !== undefined
      ? routing?.router.withdrawalCandidate?.(rendered)
      : undefined
  let entry: WaitingPersonDelivery | undefined
  if (candidate !== undefined) {
    rememberAttempt(attempts, candidate.id, candidate.attempt, STOP_WITHDRAWN_IDS_MAX)
    if (attemptAtMost(withdrawnByStops, candidate.id, candidate.attempt)) {
      lifetime.started()
      input.stderr(
        `envoy-channel: passing over attempt ${candidate.attempt} of message ${candidate.id}: a Stop withdrew it\n`,
      )
      return { early: Promise.resolve("withdrawn") }
    }
    let reserved = 0
    for (const other of reservations) {
      if (other.recipient === recipient && other.lifetime.isOpen()) reserved += 1
    }
    if (reserved >= WITHDRAWABLE_MESSAGE_LIMIT) {
      lifetime.started()
      return { early: refuseFull(candidate, recipient) }
    }
    entry = {
      recipient,
      messageId: candidate.id,
      attempt: candidate.attempt,
      lifetime,
      result: Promise.withResolvers<ChannelDeliveryResult>(),
      overflow: Promise.withResolvers<void>(),
      admitted: input.unreadPersonMessages === undefined,
      withdrawn: false,
      full: false,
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
      : turns.preparing.then<PreparedChannelHandoff | undefined>(async () => {
          checkRecipient()
          if (entry?.admission !== undefined) {
            const outcome = await entry.admission
            if (outcome !== undefined || entry.withdrawn) return undefined
            checkRecipient()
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
    turns.preparing = prepared.then(
      () => undefined,
      () => undefined,
    )
  }
  return { entry, prepared, startHandoff, guardWrite }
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
  readonly input: Pick<ChannelDeliveryInput, "dispatch" | "followedAfter" | "follows">
  readonly rendered: RenderInboundResult
  readonly raw: string
  readonly subject: string
  readonly recipient: string
  readonly follows: readonly string[] | undefined
  readonly askedFollows: readonly string[] | undefined
}

async function readWholeBody(context: WholeBodyContext): Promise<RenderInboundResult> {
  const { input, rendered, raw, subject, recipient, follows, askedFollows } = context
  return input.dispatch === undefined
    ? rendered
    : renderWithWholeBody(rendered, recipient, input.dispatch, (whole) =>
        renderInbound(raw, recipient, subject, whole, {
          follows,
          currentFollows: input.follows,
          askedFollows,
          followedAfter: input.followedAfter,
        }),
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
    ChannelWithdrawal | "withdrawn" | "refused" | { readonly settlement: Promise<MessageEnd> }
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
      reservedEntry.result.resolve(outcome)
    },
    (error: unknown) => {
      waiting.delete(reservedEntry)
      releaseSlot(reservedEntry)
      reservedEntry.result.reject(error)
    },
  )
  return reservedEntry.result.promise
}

type WaitingMarkContext = Pick<
  PersonQueuePart,
  | "waiting"
  | "stopHolds"
  | "stopsInFlight"
  | "namedByStops"
  | "withdrawnByStops"
  | "attempts"
  | "releaseSlot"
> & {
  readonly input: Pick<ChannelDeliveryInput, "identity" | "unreadPersonMessages">
}

function markWaitingMessages(context: WaitingMarkContext): ChannelWaitingMark {
  const {
    input,
    waiting,
    stopHolds,
    stopsInFlight,
    namedByStops,
    withdrawnByStops,
    attempts,
    releaseSlot,
  } = context
  const captured: WaitingPersonDelivery[] = []
  const attemptsAtPress = new Map(attempts)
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
    ids() {
      return Promise.resolve(
        captured
          .filter(
            (entry) =>
              entry.admitted && waiting.has(entry) && !entry.withdrawn && entry.lifetime.isOpen(),
          )
          .map((entry) => entry.messageId),
      )
    },
    finish(stopped) {
      const open: WaitingPersonDelivery[] = []
      for (const entry of captured) {
        if (
          !entry.marks?.delete(hold.promise) ||
          stopped === undefined ||
          entry.withdrawn ||
          entry.full ||
          !waiting.has(entry) ||
          !entry.lifetime.isOpen()
        ) {
          continue
        }
        open.push(entry)
      }
      const named = new Set(stopped)
      const taken: WaitingPersonDelivery[] = []
      for (const entry of [
        ...open.filter(({ admitted }) => admitted),
        ...open.filter(({ admitted }) => !admitted),
      ]) {
        if (
          !entry.admitted &&
          !named.has(entry.messageId) &&
          named.size >= WITHDRAWABLE_MESSAGE_LIMIT
        ) {
          entry.full = true
          entry.overflow.resolve()
          continue
        }
        named.add(entry.messageId)
        entry.withdrawn = true
        waiting.delete(entry)
        releaseSlot(entry)
        entry.lifetime.started()
        entry.result.resolve("withdrawn")
        taken.push(entry)
      }
      const stoppedAttempts: [string, number][] = (stopped ?? []).flatMap((id) => {
        const attempt = attemptsAtPress.get(id)
        return attempt === undefined ? [] : [[id, attempt]]
      })
      for (const [id, attempt] of stoppedAttempts) {
        rememberAttempt(namedByStops, id, attempt, WITHDRAWABLE_MESSAGE_LIMIT)
      }
      for (const [id, attempt] of [
        ...stoppedAttempts,
        ...taken.map(({ messageId, attempt }): [string, number] => [messageId, attempt]),
      ]) {
        rememberAttempt(withdrawnByStops, id, attempt, STOP_WITHDRAWN_IDS_MAX)
      }
      stopHolds.delete(hold.promise)
      stopsInFlight.delete(hold.promise)
      hold.resolve()
      return taken.map(({ messageId }) => messageId)
    },
  }
}

export function createChannelDelivery(
  input: ChannelDeliveryInput,
): ChannelDeliveryPath & { clearDeferredGap(): void } {
  const deliveryQueuePart = installDeliveryQueue(input)
  const { vars } = deliveryQueuePart
  const personQueuePart = installPersonQueue()
  const personRepliesPart = installPersonReplies(input, personQueuePart)
  const { inbox, queued, list, notification, passOverLateBtw, bridgeWithdrew } = {
    ...deliveryQueuePart,
    ...personRepliesPart,
  }
  let deferredGapStatus: { readonly content: string; readonly eventId?: string } | undefined
  let deferredGapGeneration = 0
  const delivery: ChannelDeliveryPath & { clearDeferredGap(): void } = {
    enqueue({ subject, raw, late, frame, deliveryKey }, lifetime) {
      const recipient = input.identity.id
      const follows = input.follows?.()
      const askedFollows = input.askedFollows?.()
      const rendered = renderInbound(raw, recipient, subject, undefined, {
        follows,
        currentFollows: input.follows,
        askedFollows,
        followedAfter: input.followedAfter,
        reofferChecks: (again) => {
          if (input.stopping?.() || !lifetime.isOpen() || input.identity.id !== recipient) return
          void delivery
            .enqueue(
              { subject, raw: again },
              {
                isOpen: lifetime.isOpen,
                started: () => undefined,
                replyOnClose: () => undefined,
              },
            )
            .then(async (result) => {
              if (typeof result !== "object") return
              if (!("settlement" in result)) await result.receipt
              else if ((await result.settlement) === true) await result.receipt?.()
            })
            .catch((error: unknown) =>
              input.stderr(
                `envoy-channel: a reinstated check settlement was not shown: ${messageFor(error)}\n`,
              ),
            )
        },
      })
      let shown = rendered
      const discard = () => shown.discardPullRequestCard?.()
      const confirmed = async (receipt?: Promise<void> | (() => Promise<void>)): Promise<void> => {
        try {
          if (receipt !== undefined) await (typeof receipt === "function" ? receipt() : receipt)
          await input.recordPullRequest?.(shown, recipient, true)
        } finally {
          discard()
        }
      }
      if (rendered.skip) return vars.tail.then(() => false)
      const malformed = refuseMalformedDelivery({ input, vars, rendered, lifetime, recipient })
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
      const person = startPersonDelivery({
        ...personQueuePart,
        ...personRepliesPart,
        input,
        rendered,
        lifetime,
        recipient,
        frame,
        checkRecipient,
      })
      if ("early" in person) return person.early
      const { entry, prepared, startHandoff, guardWrite } = person
      const run = queued<ChannelDeliveryResult>(async () => {
        await input.recordPullRequest?.(rendered, recipient, false)
        const turn = prepared === undefined ? undefined : await prepared
        const refusal = entry?.admission === undefined ? undefined : await entry.admission
        const step = personTurnStep({ entry, write: turn, refusal })
        if ("early" in step) return step.early
        const { write } = step
        checkRecipient()
        if (deferredGapStatus !== undefined) {
          const deferred = deferredGapStatus
          const generation = deferredGapGeneration
          deferredGapStatus = undefined
          try {
            if (input.notifier.card !== undefined) {
              await input.notifier.card({
                content: deferred.content,
                status: true,
                ...(deferred.eventId !== undefined ? { eventId: deferred.eventId } : undefined),
              })
            } else {
              await input.notifier.notification({
                content: deferred.content,
                status: true,
                ...(deferred.eventId !== undefined ? { eventId: deferred.eventId } : undefined),
              })
            }
            if (deferredGapGeneration === generation) input.onDeferredGapDisplayed?.()
          } catch {
            if (deferredGapGeneration === generation) {
              deferredGapStatus = deferred
            }
          }
        }
        shown =
          write === undefined
            ? await readWholeBody({
                input,
                rendered,
                raw,
                subject,
                recipient,
                follows,
                askedFollows,
              })
            : rendered
        const check = shown.pullRequestCardAtHandoff
        const text = shown.content
        const cardText =
          input.notifier.checksAtHandoff === true || check === undefined ? text : check(text)
        const content = cardText instanceof Promise ? await cardText : cardText
        checkRecipient()
        if (content === undefined) {
          await input.recordPullRequest?.(shown, recipient, false)
          return false
        }
        const outcome =
          write === undefined
            ? await guardWrite(async () => {
                startHandoff()
                input.deliveryWritten?.(deliveryKey)
                const card = {
                  ...notification(shown, content),
                  ...(input.notifier.checksAtHandoff === true && { shouldShowChecks: check }),
                }
                return shown.envelope !== undefined && input.notifier.card !== undefined
                  ? input.notifier.card(card, deliveryKey)
                  : input.notifier.notification(card, deliveryKey, () => {
                      try {
                        checkRecipient()
                      } catch (error) {
                        lifetime.notWritten?.()
                        throw error
                      }
                    })
              })
            : await write.handoff()
        if (typeof outcome === "object" && "settlement" in outcome) {
          const receipt = "receipt" in outcome ? outcome.receipt : undefined
          return {
            waits: true,
            ...(receipt === undefined ? {} : { receipt: () => confirmed(receipt) }),
            settlement: outcome.settlement
              .then(async (end) => {
                if (end === "withdrawn") {
                  discard()
                  return end
                }
                recordShownTake({ input, rendered, recipient, write, outcome: "taken" })
                list(rendered)
                if (receipt === undefined) await confirmed()
                return true as const
              })
              .catch((error: unknown) => {
                discard()
                throw error
              }),
          }
        }
        if (typeof outcome === "object" && "outcome" in outcome) {
          if (outcome.outcome !== "withdrawn") {
            throw new Error(`Claude input remains unconfirmed: ${outcome.reason}`)
          }
          const withdrawn = withdrawnPersonMessage({ rendered, write, outcome })
          return await bridgeWithdrew(withdrawn, recipient, outcome.reason)
        }
        if (outcome === "withdrawn" || outcome === "refused") {
          discard()
          return outcome
        }
        const pending =
          typeof outcome === "object" && "receipt" in outcome ? outcome.receipt : undefined
        const takenOutcome = outcome === "taken" || pending !== undefined ? "taken" : outcome
        checkSession()
        recordShownTake({ input, rendered, recipient, write, outcome: takenOutcome })
        list(rendered)
        if (pending !== undefined) return { receipt: confirmed(pending) }
        await confirmed()
        return true
      }).catch(async (error: unknown) => {
        discard()
        if (!(error instanceof SkippedChecksCard)) throw error
        await input.recordPullRequest?.(shown, recipient, false)
        return false
      })
      return reservedDeliveryResult({ ...personQueuePart, entry, run })
    },
    markWaitingPersonMessages() {
      return markWaitingMessages({ ...personQueuePart, input })
    },
    notice(content, addressed, identity, session = input.identity.id) {
      return queued(async () => {
        if (input.stopping?.() === true) return
        if (addressed !== undefined && addressed !== input.identity.id) {
          throw new Error(
            `the notice names session ${addressed}, and this process serves ${input.identity.id}`,
          )
        }
        const card = { content, ...(identity === undefined ? { session } : { identity }) }
        if (input.notifier.card !== undefined) await input.notifier.card(card)
        else await input.notifier.notification(card)
      })
    },
    status(content, context, gap) {
      const generation = deferredGapGeneration
      const session = input.identity.id
      return queued(async () => {
        if (input.stopping?.() === true) return
        if (gap === true) {
          deferredGapStatus = undefined
        }
        const eventId = typeof context === "string" ? context : undefined
        const line = typeof context === "object" ? context : undefined
        const about = { session, ...(line === undefined ? {} : { line }) }
        const shown = {
          content,
          status: true,
          ...about,
          ...(eventId !== undefined ? { eventId } : {}),
        } as const
        try {
          if (input.notifier.card !== undefined) await input.notifier.card(shown)
          else await input.notifier.notification(shown)
        } catch (error) {
          if (gap === true && deferredGapGeneration === generation) {
            deferredGapStatus = { content, ...(eventId !== undefined ? { eventId } : undefined) }
          }
          throw error
        }
      })
    },
    inbox() {
      return inbox.deliveries()
    },
    clearDeferredGap() {
      deferredGapStatus = undefined
      deferredGapGeneration++
    },
  }
  return delivery
}

const REDIAL_FLUSH_RETRY_MS = 250
const UNREAD_TRANSCRIPT_RETRY_MS = 1_000

const isDeferred = (error: unknown): boolean => error instanceof StartupDeferral
const isNotSent = (error: unknown): boolean =>
  isDeferred(error) || error instanceof ModRequestNotSentError

async function untilShown(
  show: () => Promise<unknown>,
  stopping: () => boolean,
  comesAgain = isNotSent,
): Promise<void> {
  while (!stopping()) {
    try {
      await show()
      return
    } catch (error) {
      if (!comesAgain(error)) throw error
    }
    await new Promise((resolve) => setTimeout(resolve, UNREAD_TRANSCRIPT_RETRY_MS))
  }
}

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

const canConfirm = ({ inputUuid, correlatedAnswers }: InboxCapabilities): boolean =>
  inputUuid && correlatedAnswers

export function sessionHostRecords(session: {
  readonly served: string
  readonly transcript: string
  readonly configDir: string
  readonly requiresKeeper: boolean
  readonly bridge?: Pick<ReturnType<typeof createInboxNotifier>, "capabilities"> | undefined
  readonly offered?: InboxCapabilities | undefined
}): ClaudeRecordsConfig | undefined {
  const { bridge, configDir, offered, requiresKeeper } = session
  if (session.served !== session.transcript) return undefined
  if (!requiresKeeper && offered !== undefined && !canConfirm(offered)) return undefined
  return {
    configDir,
    requiresKeeper,
    ...(bridge === undefined
      ? {}
      : {
          ready: async () => {
            if (!canConfirm(await bridge.capabilities())) {
              throw new Error(
                "the Legion bridge has no stable input UUID and correlated-answer capability",
              )
            }
          },
        }),
  }
}

class RecordsRefusedError extends Error {}

class RecordsClosedError extends Error {
  constructor(reason: string) {
    super(`durable delivery is disconnected: ${reason}`)
  }
}

function openClaudeRecords(
  config: ClaudeRecordsConfig,
  stateDirectory: string,
  replaced: (reason: string) => void,
): OpenHostRecords {
  return async ({ binding, listenerTopics, steps }) => {
    await config.ready?.()
    const launcher =
      config.keeper ??
      (config.requiresKeeper ? createClaudeKeeper({ sessionId: binding.sessionId }) : undefined)
    const pod = launcher === undefined ? {} : { keeper: watchKeeperOwner(launcher, replaced) }
    const { claudeStartedAt, configDir } = config
    const records = createClaudeHostRecords({ binding, claudeStartedAt, configDir, steps, ...pod })
    const restored = await takeOverClaudeRecords({
      binding,
      records,
      stateDirectory,
      ...pod,
      listenerTopics,
    })
    return restored.kind === "found"
      ? { kind: "found", value: { records, view: restored.value } }
      : restored
  }
}

interface RestoredDelivery {
  readonly sessionID: string
  readonly state: ReplayStateWriter
  readonly snapshot: ConsumerDeliverySnapshot
}

const consumerSnapshot = ({ consumer }: ReplayStateFile): ConsumerDeliverySnapshot => ({
  ...consumer,
  follows: { ...consumer?.follows },
})

function savePosition(
  { state, snapshot }: Pick<RestoredDelivery, "state" | "snapshot">,
  sessionStderr: (line: string) => void,
): void {
  state.consumer(snapshot).catch((error: unknown) => {
    sessionStderr(
      `envoy-channel: could not persist the consumer delivery state — ${messageFor(error)}\n`,
    )
  })
}

interface AwaitedRole {
  readonly role: string
  readonly from: string
  readonly since: number
  readonly isTold: boolean
}

interface ChannelSessionStateOf<Routing, RecordRouting, Records, RecordDelivery> {
  directSubject: LegacyAgentSubject
  connection: ChannelConnection
  followSession: (() => Promise<void>) | undefined
  connectionLost: LostConnection | undefined
  routing: Routing | undefined
  recordRouting: RecordRouting | undefined
  heldRole: string | undefined
  shuttingDown: boolean
  replaced: boolean
  recorded: Records | undefined
  recordDelivery: RecordDelivery | undefined
  tellUntold: (() => Promise<void>) | undefined
  sessionEnd: ModSessionEndReason | undefined
  cleared: { readonly records: Records; readonly moved: () => void } | undefined
  registryWrites: Promise<unknown>
  ledgerBound: string | undefined
  stateWriter: ReplayStateWriter | undefined
  readonly replayWriters: Map<string, ReplayStateWriter>
  removals: (Removals & { readonly end: () => void }) | undefined
  handoffDeliveryPending: boolean
  unopened: RestoredDelivery | undefined
  isForkUnsaved: boolean
  saveRefused: PromiseWithResolvers<string>
  sessionLeft: PromiseWithResolvers<void>
  relay: Relay | undefined
  shortRegistryKeys: Map<string, string> | undefined
  areTopicsUnread: boolean
  startOpening: Promise<void> | undefined
  roleTransferFrom: string | undefined
  roleAwaited: AwaitedRole | undefined
  cameFrom: string | undefined
  resumed: string | undefined
  regained: RoleRegainHook | undefined
  roleTransferFailureReported: boolean
  registrationFailed: boolean
  takenWishes: { readonly sessionID: string; readonly topics: readonly string[] } | undefined
  native: NativeChannel | undefined
}

type ChannelSessionState = ChannelSessionStateOf<
  UserTurnRouting,
  RecordedTurnRouting,
  ClaudeRecordRuntime,
  ClaudeRecordDelivery
>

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
    recordRouting: undefined,
    heldRole: undefined,
    shuttingDown: initial.shuttingDown,
    replaced: false,
    recorded: undefined,
    recordDelivery: undefined,
    tellUntold: undefined,
    sessionEnd: undefined,
    cleared: undefined,
    registryWrites: Promise.resolve(),
    ledgerBound: undefined,
    stateWriter: undefined,
    replayWriters: new Map(),
    removals: undefined,
    handoffDeliveryPending: false,
    unopened: undefined,
    isForkUnsaved: false,
    saveRefused: Promise.withResolvers<string>(),
    sessionLeft: Promise.withResolvers<void>(),
    relay: undefined,
    shortRegistryKeys: undefined,
    areTopicsUnread: false,
    startOpening: undefined,
    roleTransferFrom: undefined,
    roleAwaited: undefined,
    cameFrom: undefined,
    resumed: undefined,
    regained: undefined,
    roleTransferFailureReported: false,
    registrationFailed: false,
    takenWishes: undefined,
    native: undefined,
  }
}

interface ChannelSessionLaterOf<Turns> {
  closingRelays: Map<string, { readonly closed: Promise<void>; readonly turns: Turns | undefined }>
  openDelivery: () => Promise<void>
  registrations: RegistrationLane<SubscribeResult | undefined>
  heartbeat: (fromRetry?: boolean) => Promise<void>
  replaced: (reason: string) => void
  unfollow: (
    topics: readonly string[] | undefined,
    closedCard?: {
      readonly issuedAt: number | undefined
      readonly registryFirst?: boolean
      readonly isPending?: (() => Promise<boolean>) | undefined
    },
  ) => Promise<UnsubscribeAnswer>
  restoreFollows: (session: string, topics: readonly PullRequestFollowToRestore[]) => Promise<void>
  removalFollows: Pick<
    RemovalHost,
    "turns" | "isFollowed" | "isFollowedAfter" | "cleared" | "inTurn" | "unfollow"
  > & {
    readonly drop: (topics: readonly string[]) => void
  }
}

type ChannelSessionLater = ChannelSessionLaterOf<UserTurnState>

interface DispatchRepliesContext {
  readonly identity: Pick<SessionIdentity, "id" | "directory">
  readonly options: Pick<DispatchSessionOptions, "userAgent" | "configFile" | "namesPath">
}

function dispatchReplies(context: DispatchRepliesContext) {
  const { identity, options } = context
  const userAgent = options.userAgent ?? CLAUDE_ENVOY_USER_AGENT
  const reply: UserTurnRouterOptions["reply"] = (target, result, acceptingSessionId, client) =>
    postDispatchReply(
      identity,
      options.configFile,
      target,
      result,
      userAgent,
      acceptingSessionId,
      client,
      options.namesPath,
    )
  const deliveryReply: ChannelReply = (target, result, recipient, client) =>
    postDispatchReply(
      { id: recipient, directory: identity.directory },
      options.configFile,
      target,
      result,
      userAgent,
      recipient,
      client,
      options.namesPath,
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
  const routers = new Set<
    Pick<UserTurnRouter, "idle"> & Partial<Pick<UnrecordedTurnRouter, "answersPosted">>
  >()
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
      : {
          unreadPersonMessages: async (timeoutMs) =>
            (await terminalMod.stopState(timeoutMs)).unread,
        }),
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

interface RecordedDeliveryContext {
  readonly vars: Pick<ChannelSessionState, "recordDelivery" | "native">
  readonly legacyDelivery: ChannelDeliveryPath & { clearDeferredGap(): void }
}

function recordedDeliveryPath(
  context: RecordedDeliveryContext,
): ChannelDeliveryPath & { clearDeferredGap(): void } {
  const { vars, legacyDelivery } = context
  return {
    enqueue: (frame, lifetime) => (vars.recordDelivery ?? legacyDelivery).enqueue(frame, lifetime),
    inbox: () => (vars.recordDelivery ?? legacyDelivery).inbox(),
    notice: (content, addressed, identity, session) =>
      (vars.recordDelivery ?? legacyDelivery).notice(content, addressed, identity, session),
    status: (content, context, gap) =>
      (vars.recordDelivery ?? legacyDelivery).status(content, context, gap),
    markWaitingPersonMessages: () => {
      const relayed = () => (vars.recordDelivery ?? legacyDelivery).markWaitingPersonMessages()
      return vars.native?.markStop(relayed) ?? relayed()
    },
    clearDeferredGap: () => legacyDelivery.clearDeferredGap(),
  }
}

interface RecordedTurnStopContext {
  readonly options: Pick<DispatchSessionOptions, "hostRecords">
  readonly vars: Pick<ChannelSessionState, "recordDelivery" | "native">
  readonly stopHost: ChannelTurnStop | undefined
}

function recordedTurnStop(context: RecordedTurnStopContext): ChannelTurnStop | undefined {
  const { options, vars, stopHost } = context
  return stopHost === undefined
    ? undefined
    : {
        get capability() {
          return stopHost.capability
        },
        ...(stopHost.watchTurns === undefined ? {} : { watchTurns: stopHost.watchTurns }),
        async stopTurn(turn) {
          const records = vars.recordDelivery
          const outcome = await stopHost.stopTurn(turn)
          const onNative = vars.native?.stopped(
            outcome,
            async (attempts) => (await records?.newestOf(attempts)) ?? [],
          )
          if (outcome.outcome !== "stopped" || options.hostRecords === undefined) {
            await onNative
            return outcome
          }
          const named = await Promise.all([onNative, records?.savedWithdrawals(outcome.withdrawn)])
          const withdrawn = [...new Set(named.flatMap((ids) => ids ?? []))]
          return {
            outcome: "stopped",
            withdrawn: withdrawn.slice(0, AGENT_STREAM_LIMITS.withdrawnMessages),
          }
        },
      }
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
  const { identity } = options
  const directSubject = legacyAgentSubject(identity.id)
  const connection = options.connection
  const followSession = options.followSession
  const lostConnections = new WeakSet<ChannelConnection>()
  const watchedConnections = new WeakSet<ChannelConnection>()
  const { reply, deliveryReply } = dispatchReplies({ identity, options })
  const userTopics = new FollowedTopics()
  const topicTurns = createTopicTurns()
  const vars = newChannelSessionState({
    directSubject,
    connection,
    followSession,
    shuttingDown: options.startSignal?.aborted === true,
  })
  options.startSignal?.addEventListener(
    "abort",
    () => {
      void ledger.leave()
      vars.shuttingDown = true
    },
    { once: true },
  )
  const sessionStderr = gatedStderr(() => vars.shuttingDown)
  const terminalMod = turnStopParts?.terminalMod({ options })
  const { landing, routers, taken } = personTurnSetup({ options, sessionStderr })
  const { recordRuntimes, recordSteps, retireRecords, recordsEnd, closeRecords, endRecords } =
    claudeRecordLifetime()
  if (vars.shuttingDown) void closeRecords()
  else options.startSignal?.addEventListener("abort", closeRecords, { once: true })
  const userFollows = (): readonly string[] => [...userTopics]
  const userAskedFollows = (): readonly string[] => userTopics.asked()
  const followAskedAt = (topic: string): number | undefined =>
    topicTurns.ownAskAt(topic, Number.POSITIVE_INFINITY) ??
    vars.stateWriter?.state().consumer?.follows[topic]
  const restoreCardFollows = (
    session: string,
    follows: readonly PullRequestFollowToRestore[],
  ): Promise<void> => later.restoreFollows(session, follows)
  const endCardFollows = async (
    topics: readonly string[],
    closedAt: number | undefined,
    sessionID: string,
    retry = false,
    registryFirst = false,
    isPending?: (() => Promise<boolean>) | undefined,
  ): Promise<void> => {
    if (identity.id !== sessionID || vars.shuttingDown || vars.replaced) {
      if (retry) throw new LoggableError("the session left before ending its follows")
      return
    }
    await later.unfollow(topics, { issuedAt: closedAt, registryFirst, isPending }).then(
      ({ registration_error: error, warnings = [] }) => {
        const trouble = [...(error === undefined ? [] : [error]), ...warnings]
        if (trouble.length === 0) return
        if (retry) throw new LoggableError(trouble.join("; "))
        sessionStderr(
          `envoy-channel: the end of the follows of a closed pull request (${topics.join(", ")}) is not complete — ${trouble.join("; ")}\n`,
        )
      },
      (error: unknown) => {
        if (retry) throw error
        sessionStderr(
          `envoy-channel: the follows of a closed pull request stay (${topics.join(", ")}) — ${messageFor(error)}\n`,
        )
      },
    )
  }
  const finishingLegacyCloses = new WeakMap<ReplayStateWriter, Set<string>>()
  const retryLegacyCloses = (): void => {
    const writer = vars.stateWriter
    const change = writer?.changePullRequestCloses
    if (writer === undefined || change === undefined || vars.shuttingDown) return
    const session = identity.id
    const running = finishingLegacyCloses.get(writer) ?? new Set<string>()
    finishingLegacyCloses.set(writer, running)
    const isReopened = (close: NonNullable<ReplayStateFile["pullRequestCloses"]>[number]) =>
      writer
        .state()
        .pullRequestReopens?.some(
          ({ key, at }) => key === close.key && reopenedAfterClose(at, close.at, close.merged),
        ) === true
    for (const close of writer.state().pullRequestCloses ?? []) {
      if (running.has(close.id) || close.restored === true) continue
      const reopen = isReopened(close)
      if (close.ended === true && !reopen) continue
      if (
        reopen &&
        (close.seenAt ?? close.issuedAt ?? close.at) + DELIVERY_DUPLICATE_WINDOW_MS <= Date.now()
      )
        continue
      running.add(close.id)
      const current = () =>
        vars.stateWriter === writer && identity.id === session
          ? writer.state().pullRequestCloses?.find(({ id }) => id === close.id)
          : undefined
      const finish = async (): Promise<void> => {
        if (reopen) {
          const kept = current()
          if (kept === undefined) return
          const follows = closeRestoration(kept, userTopics.blockedPullRequestBases)
          if (follows.length > 0) await restoreCardFollows(session, follows)
        } else {
          await endCardFollows(close.topics, close.issuedAt, session, true, true, async () => {
            const kept = current()
            return kept !== undefined && !isReopened(kept)
          })
        }
        await change((list) =>
          list.map((item) =>
            item.id === close.id
              ? { ...item, ...(reopen ? { restored: true } : { ended: true }) }
              : item,
          ),
        )
      }
      void finish()
        .finally(() => running.delete(close.id))
        .then(
          () => retryLegacyCloses(),
          (error: unknown) =>
            sessionStderr(
              `envoy-channel: the follows of a closed pull request could not be updated: ${messageFor(error)}\n`,
            ),
        )
    }
  }
  const recordLegacyPullRequest: NonNullable<ChannelDeliveryInput["recordPullRequest"]> = async (
    rendered,
    session,
    shown,
  ) => {
    if (session !== identity.id) return
    const saveChecks = async (): Promise<void> => {
      const evidence = rendered.pullRequestChecksEvidence?.()
      if (evidence !== undefined) await vars.stateWriter?.savePullRequestChecks?.(evidence)
    }
    const change = vars.stateWriter?.changePullRequestCloses
    if (!shown) {
      const reopen = pullRequestReopenSeen(rendered)
      if (reopen !== undefined) {
        await vars.stateWriter?.savePullRequestReopened?.(reopen)
        retryLegacyCloses()
      }
      await saveChecks()
      return
    }
    const close = pullRequestCloseShown(rendered, { askedFollows: userAskedFollows, followAskedAt })
    await saveChecks()
    const id = rendered.envelope?.event_id
    if (close === undefined || id === undefined) return
    if (change === undefined) {
      const isPending = async () => rendered.afterPullRequestCardShown?.() !== undefined
      void retryUnsavedPullRequestRemoval(
        () => endCardFollows(close.topics, close.issuedAt, session, true, true, isPending),
        () => !vars.shuttingDown && !vars.replaced && identity.id === session,
      ).catch((error: unknown) =>
        sessionStderr(
          `envoy-channel: the follows of a closed pull request stay — ${messageFor(error)}\n`,
        ),
      )
      return
    }
    const seenAt = Date.now()
    await change((pending) => {
      if (
        pending.some(
          (item) =>
            item.id === id ||
            (item.key === close.key &&
              ((item.merged === true && close.merged !== true) || item.at > close.at)),
        )
      )
        return pending
      const keep = pending.filter(
        (item) =>
          item.key !== close.key &&
          ((item.ended !== true && item.restored !== true) ||
            (item.seenAt ?? item.issuedAt ?? item.at) + DELIVERY_DUPLICATE_WINDOW_MS > seenAt),
      )
      return [
        ...keep,
        { ...close, id, topics: [...close.topics], named: close.named && [...close.named], seenAt },
      ]
    })
    retryLegacyCloses()
  }
  const legacyInput: ChannelDeliveryInput = {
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
    onDeferredGapDisplayed: () => {
      if (deferredGapIdentity !== undefined) {
        const { epoch, relay } = deferredGapIdentity
        deferredGapIdentity = undefined
        if (gapEpoch === epoch && vars.relay === relay && relay !== undefined) {
          gapAckPending = { epoch, relay }
        }
      }
    },
    follows: userFollows,
    askedFollows: userAskedFollows,
    followedAfter: topicTurns.isFollowedAfterClose,
    recordPullRequest: recordLegacyPullRequest,
  }
  const { bridgeQueue, unreadPersonMessages } = legacyInput
  const legacyDelivery = createChannelDelivery(legacyInput)
  const delivery = recordedDeliveryPath({ vars, legacyDelivery })
  const { turnStopLifetime, turnStop: stopHost } = turnStopParts?.start({
    options,
    identity,
    delivery,
    sessionStderr,
  }) ?? { turnStopLifetime: undefined, turnStop: undefined }
  const turnStop = recordedTurnStop({ options, vars, stopHost })
  const showNotice = async (
    notice: string,
    addressed?: string,
    session = identity.id,
    comesAgain = isNotSent,
  ): Promise<void> => {
    await untilShown(
      () => delivery.notice(notice, addressed, undefined, session),
      () => vars.shuttingDown,
      comesAgain,
    )
  }
  const tell: TellSession = (notice, addressed) => {
    if (vars.shuttingDown || addressed !== identity.id) return
    const content = answerNotice(notice)
    const telling = options.notifier.note?.(content) ?? showNotice(content, addressed)
    telling.catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: the session was not told of an answer that Dispatch did not store — ${messageFor(error)}\n`,
      )
    })
  }
  const tellAnswer = async (
    notice: string,
    addressed: string,
    named: HandledIdentity,
  ): Promise<void> => {
    const requireSession = (): void => {
      if (vars.shuttingDown || addressed !== identity.id) throw new DeliveryVisitEndedError()
    }
    let isLogged = false
    for (;;) {
      requireSession()
      let isTold = true
      try {
        await (options.notifier.note?.(notice) ?? delivery.notice(notice, addressed, named))
      } catch (error) {
        isTold = false
        if (!(error instanceof StartupDeferral || isLogged)) {
          isLogged = true
          sessionStderr(
            `envoy-channel: the session was not told yet of an answer that Dispatch did not store — ${messageFor(error)}\n`,
          )
        }
      }
      requireSession()
      if (isTold) return
      await delay(UNREAD_TRANSCRIPT_RETRY_MS)
    }
  }
  const showStatus = (
    content: string,
    context?: string | StatusLine,
    gap?: boolean,
  ): Promise<void> =>
    vars.shuttingDown ? Promise.resolve() : delivery.status(content, context, gap)
  const handoffFile = handoffFileOf({ options })
  const sessionBefore = async (sessionId: string): Promise<string | undefined> => {
    try {
      return await readLeftSession(options.stateDirectory, sessionId)
    } catch (error) {
      sessionStderr(
        `envoy-channel: could not read which session ${sessionId} replaces (${messageFor(error)}); its next start reads it again\n`,
      )
      return undefined
    }
  }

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
      async () => {
        if (vars.replaced || vars.native?.wasNative(sessionID) === true) return
        await options.client.unregisterSession({
          sessionID,
          clientInstanceID: options.clientInstanceID,
          ...(timeoutMs === undefined ? {} : { timeoutMs }),
        })
      },
      settleFor,
    )
  }

  const dedupe = createDeliveryDedupe()

  let gapEpoch = 0
  let gapAckPending: { readonly epoch: number; readonly relay: typeof vars.relay } | undefined
  let deferredGapIdentity: { readonly epoch: number; readonly relay: typeof vars.relay } | undefined

  const displayPendingGap = (): void => {
    if (
      gapAckPending !== undefined &&
      gapAckPending.epoch === gapEpoch &&
      gapAckPending.relay === vars.relay &&
      gapAckPending.relay !== undefined
    ) {
      gapAckPending.relay.delivery.gapDisplayed()
    }
    gapAckPending = undefined
  }

  const tellGapNotice = (notice: ConsumerGapNotice): Promise<void> => {
    if (notice.kind === "retention_gap") {
      const epoch = ++gapEpoch
      const relay = vars.relay
      const eventId = notice.id ?? `retention-gap:${notice.stream ?? ""}`
      if (options.notifier.retentionGap !== undefined) {
        return options.notifier.retentionGap(identity.id, eventId, gapNoticeText(notice), () => {
          if (gapEpoch === epoch && vars.relay === relay && relay !== undefined) {
            relay.delivery.gapDisplayed()
          }
        })
      }
      return showStatus(gapNoticeText(notice), eventId, true).then(
        () => {
          if (gapEpoch === epoch && vars.relay === relay && relay !== undefined) {
            gapAckPending = { epoch, relay }
          }
        },
        (error: unknown) => {
          deferredGapIdentity = { epoch, relay }
          throw error
        },
      )
    }
    return showNotice(gapNoticeText(notice)).catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: ${notice.message} (the session could not be told — ${messageFor(error)})\n`,
      )
      throw error
    })
  }

  const ledger: DeliveryLedger = createDeliveryLedger({
    host: {
      sessionID: () =>
        vars.shuttingDown || vars.ledgerBound !== identity.id ? undefined : identity.id,
      followedSubjects: () => replayFollowedSubjects(vars.directSubject, userTopics),
      blockedPullRequestBases: () => userTopics.blockedPullRequestBases,
      ...(options.hostRecords === undefined ? {} : { askedSubjects: () => userTopics.asked() }),
      showFailureNotice: (addressed, notice) =>
        showNotice(envoyNoticeText(failureNoticeFields(notice)), addressed, undefined, isDeferred),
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
      write: async (change) => {
        if (vars.native?.stands() === true) return undefined
        const snapshot = change.snapshot()
        const waiting = vars.native?.waiting()
        return await Promise.race([
          vars.stateWriter?.ledger(snapshot).then((saved) => {
            waiting?.savedIn(snapshot.state?.topics ?? [])
            return saved
          }),
          vars.sessionLeft.promise.then(() => undefined),
        ])
      },
    },
  })
  const refusalOf = (save: Promise<unknown>): Promise<string | undefined> =>
    Promise.race([save.then(() => undefined), vars.saveRefused.promise])

  return {
    retryLegacyCloses,
    vars,
    identity,
    lostConnections,
    watchedConnections,
    reply,
    deliveryReply,
    userTopics,
    userFollows,
    userAskedFollows,
    endCardFollows,
    followAskedAt,
    restoreCardFollows,
    topicTurns,
    sessionStderr,
    landing,
    routers,
    taken,
    bridgeQueue,
    unreadPersonMessages,
    recordRuntimes,
    recordSteps,
    retireRecords,
    recordsEnd,
    closeRecords,
    endRecords,
    delivery,
    turnStopLifetime,
    turnStop,
    showNotice,
    tell,
    tellAnswer,
    showStatus,
    handoffFile,
    sessionBefore,
    serialized,
    shutdownSettleMs,
    deregister,
    dedupe,
    tellGapNotice,
    displayPendingGap,
    refusalOf,
    ledger,
  }
}

type ChannelSetupPart = ReturnType<typeof installChannelSetup>

type TurnRestoreScope = Pick<PersonTurnSetup, "routers" | "taken"> & {
  readonly identity: Pick<SessionIdentity, "id">
  readonly reply: UserTurnRouterOptions["reply"]
  readonly deliveryReply: ChannelReply
  readonly tell: TellSession
  readonly sessionStderr: (line: string) => void
}

function installTurnRestore(
  options: DispatchSessionOptions,
  scope: TurnRestoreScope,
  vars: ChannelSessionState,
  later: ChannelSessionLater,
) {
  const { identity, reply, tell, sessionStderr, routers, taken } = scope
  const restoreTurns = async (): Promise<void> => {
    vars.routing = undefined
    vars.recordRouting = undefined
    if (options.hostRecords !== undefined) {
      const active = vars.recorded
      if (active === undefined || options.router === undefined) return
      const state = claudeRecordTurnState(active)
      const replyForSession: UserTurnRouterOptions["reply"] = (target, result, _, client) =>
        scope.deliveryReply(target, result, active.binding.sessionId, client)
      const router = options.router(state, replyForSession, taken, tell, active)
      routers.add(router)
      vars.recordRouting = { router, state }
      return
    }
    const build = options.router
    if (build === undefined) return
    const route = (state: UserTurnState): UserTurnRouting => {
      const router = build(state, reply, taken, tell)
      routers.add(router)
      return { router, state }
    }
    const closing = later.closingRelays.get(identity.id)?.turns
    if (closing !== undefined) {
      vars.routing = route(closing)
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
    vars.routing = route(userTurnState(file, restored))
  }

  return { restoreTurns }
}

type TurnRestorePart = ReturnType<typeof installTurnRestore>

interface RelayHandoff {
  readonly frame: ConsumerFrame
  readonly claim: DeliveryClaim
  handed: boolean
  waits: boolean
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

function unsubscribedReason(relay: Relay | undefined): string | undefined {
  if (relay === undefined || relay.subscription !== undefined) return undefined
  return relay.stopped === undefined
    ? "nothing is subscribed to it on the current connection"
    : natsFailureReason(relay.stopped.error)
}

interface TurnRoutingContext {
  readonly vars: Pick<ChannelSessionState, "routing" | "recordRouting">
}

function routedTurnState(context: TurnRoutingContext): UserTurnState | undefined {
  const { vars } = context
  return (vars.recordRouting ?? vars.routing)?.state
}

interface HeldRolesContext {
  readonly vars: Pick<ChannelSessionState, "heldRole">
}

function heldRoles(context: HeldRolesContext): readonly string[] {
  const { vars } = context
  return vars.heldRole === undefined ? [] : [vars.heldRole]
}

interface RoleTopicsContext {
  readonly followedTopics: Pick<ChannelTopics, "topics">
  readonly role: string
}

function topicsOfRole(context: RoleTopicsContext): string[] {
  const { followedTopics, role } = context
  return followedTopics.topics().filter((topic) => controllerNoticeRole(topic) === role)
}

interface RoleHoldContext extends RoleTopicsContext {
  readonly identity: Pick<SessionIdentity, "id">
  readonly vars: Pick<ChannelSessionState, "heldRole" | "relay">
}

function holdRole(context: RoleHoldContext): void {
  const { identity, vars, role } = context
  vars.heldRole = role
  if (vars.relay?.sessionID === identity.id) {
    vars.relay.delivery.resumeFollows(topicsOfRole(context))
  }
}

interface RoleEndContext extends RoleTopicsContext {
  readonly identity: Pick<SessionIdentity, "id">
  readonly vars: Pick<ChannelSessionState, "relay">
}

function endRole(context: RoleEndContext): void {
  const { identity, vars } = context
  if (vars.relay?.sessionID !== identity.id) return
  vars.relay.delivery.endFollowsAt(topicsOfRole(context), Date.now())
}

interface WithheldTopicsContext extends HeldRolesContext {
  readonly followedTopics: Pick<ChannelTopics, "topics">
}

function withheldRoleTopics(context: WithheldTopicsContext): readonly string[] {
  const { vars, followedTopics } = context
  return followedTopics.topics().filter((topic) => {
    const role = controllerNoticeRole(topic)
    return role !== undefined && role !== vars.heldRole
  })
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
    userFollows,
    topicTurns,
    sessionStderr,
    delivery,
    showNotice,
    serialized,
    dedupe,
    tellGapNotice,
    refusalOf,
    ledger,
  } = scope
  const heartbeat: ChannelSessionLater["heartbeat"] = (...args) => later.heartbeat(...args)
  const openDelivery: ChannelSessionLater["openDelivery"] = () => later.openDelivery()

  const closingRelays = new Map<
    string,
    { readonly closed: Promise<void>; readonly turns: UserTurnState | undefined }
  >()
  later.closingRelays = closingRelays
  const refusedFollows = new RefusedFollows()
  const relayOpen = (owner: Relay): boolean =>
    !vars.shuttingDown && vars.relay === owner && owner.sessionID === identity.id
  const closedRelayRefusal = (): CloseRefusal => (vars.shuttingDown ? "shutdown" : "switch")
  let answeredStreamID: string | undefined

  const closeRemovedSubscriptions = async (frame: ConsumerFrame): Promise<void> => {
    if (vars.removals !== undefined) {
      const request = removalRequest(frame, identity.id, (line) =>
        sessionStderr(`envoy-channel: ${line}\n`),
      )
      if (request !== undefined) await vars.removals.carryOut(request)
      return
    }
    await closeReplayedRemoval(frame, {
      sessionID: identity.id,
      relay: vars.relay?.sessionID === identity.id ? vars.relay.delivery : undefined,
      endedBy: (named) => userTopics.endedBy(named),
      close: (topic) => userTopics.delete(topic),
      unregister: unfollowRemovedTopics,
      followedChanged: (closed) => ledger.followedChanged(closed),
    })
  }

  const finishClosedHandoff = (
    handoff: RelayHandoff,
    refusal: CloseRefusal,
  ): Promise<void> | undefined => {
    const giveBack = (): void => {
      handoff.claim.release()
      handoff.frame.nak(refusal)
    }
    if (handoff.replyOnClose === undefined || vars.replaced) {
      giveBack()
      return undefined
    }
    if (!handoff.handed || handoff.waits) handoff.claim.release()
    handoff.closing ??= handoff
      .replyOnClose()
      .then((answer) => (answer === "nak" ? giveBack() : handoff.frame.done()))
    return handoff.closing
  }

  const wentBack = returnsLog((line) => sessionStderr(`envoy-channel: ${line}\n`))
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
    if (vars.recorded !== undefined) {
      const handoff: RelayHandoff = {
        frame,
        claim: { release() {}, settle() {} },
        handed: false,
        waits: false,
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
            deliveryKey: relayDeliveryKey(deliveryIdentity(frame.data), frame.subject),
          },
          {
            isOpen: () => relayOpen(owner),
            isWanted: async () => {
              while (
                relayOpen(owner) &&
                !frame.isFollowed() &&
                (await takeSavedFollows()) !== undefined
              ) {
                await vars.recorded?.read()
              }
              return frame.isFollowed()
            },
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
        if (
          error instanceof CommandAtWorkError ||
          error instanceof TakeUnansweredError ||
          (error instanceof StopUnreadError && !error.refused)
        ) {
          wentBack(owner.sessionID, error)
          frame.nak("other")
          return
        }
        if (error instanceof StartupDeferral) {
          frame.nak("startup_deferral")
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
    const handoff: RelayHandoff = {
      frame,
      claim,
      handed: false,
      waits: false,
      replyOnClose: undefined,
    }
    owner.handoffs.add(handoff)
    let outcome: ChannelDeliveryOutcome | RelaySettlement
    let receiptPromise: Promise<void> | undefined
    try {
      const queued = delivery.enqueue(
        {
          subject: frame.subject,
          raw: frame.data,
          late: frame.late,
          frame,
          deliveryKey: relayDeliveryKey(identityOf, frame.subject),
        },
        {
          isOpen: () => relayOpen(owner),
          started: () => {
            handoff.handed = true
            handoff.replyOnClose = undefined
          },
          notWritten: () => {
            handoff.handed = false
          },
          replyOnClose: (reply) => {
            handoff.replyOnClose = reply
          },
        },
      )
      frame.release()
      const result = await queued
      if (typeof result !== "object") outcome = result
      else if ("settlement" in result) {
        handoff.waits = result.waits === true
        if (handoff.waits && !relayOpen(owner)) {
          await finishClosedHandoff(handoff, closedRelayRefusal())
          return
        }
        outcome = await result.settlement
        receiptPromise = outcome === true ? result.receipt?.() : undefined
      } else {
        receiptPromise = result.receipt
        outcome = true
      }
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
    if (receiptPromise !== undefined) {
      try {
        await receiptPromise
      } catch {
        claim.release()
        frame.nak("other")
        return
      }
    }
    if (identityOf !== undefined) await ledger.recordDeliveredFor(owner.sessionID, identityOf)
    claim.settle()
    frame.done()
    owner.delivery.persist()
  }

  const openRelay = (
    { sessionID, state, snapshot }: RestoredDelivery,
    topics: readonly string[],
    link: { readonly connection: ChannelConnection } = vars,
  ): void => {
    closeRelay()
    let gapRegistrationPending = false
    const records = vars.recorded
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
                  frameIdentity(
                    sessionId,
                    renderInbound(JSON.stringify(envelope), sessionId, undefined, undefined, {
                      follows: userFollows(),
                    }),
                  ),
                  { kind: "failed", shown: false, reason: messageFor(error) },
                )
                return true
              },
            },
      host: {
        deliver: (frame) => deliverRelayed(owner, frame),
        judgesUnfollowed: records !== undefined,
        mayHandleUnfollowed: ({ data, subject }) => {
          const reopen = pullRequestReopenKey(data, subject)
          return (
            reopen !== undefined &&
            vars.stateWriter
              ?.state()
              .pullRequestCloses?.some(
                (close) =>
                  close.key === reopen &&
                  close.merged !== true &&
                  close.restored !== true &&
                  (close.seenAt ?? close.issuedAt ?? close.at) + DELIVERY_DUPLICATE_WINDOW_MS >
                    Date.now(),
              ) === true
          )
        },
        gap: (notice) => {
          const told = tellGapNotice(notice)
          vars.removals?.ask()
          return told
        },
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
                  () => {
                    if (vars.recorded !== records) throw new DeliveryVisitEndedError()
                  },
                )
                gapRegistrationPending = true
                vars.removals?.ask()
              },
            }),
        log: (message, error) => {
          sessionStderr(
            `envoy-channel: ${message}${error === undefined ? "" : ` — ${messageFor(error)}`}\n`,
          )
        },
      },
      publish: (reply, body) => link.connection.publish(reply, encoder.encode(body)),
      persist: (snapshot) => {
        if (vars.relay !== owner) return false
        const saved = state.consumer(snapshot)
        if (gapRegistrationPending) {
          gapRegistrationPending = false
          void registrations.register().catch((error: unknown) => {
            sessionStderr(`envoy-channel: could not confirm the saved gap — ${messageFor(error)}\n`)
          })
        }
        return saved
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
    vars.relay = owner
    consumer.adoptFollows(topics)
    vars.removals?.start()
    subscribeRelay(owner)
  }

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

  const subscribeAgain = (owner: Relay): boolean => {
    try {
      subscribeRelay(owner)
      return true
    } catch (error) {
      owner.stopped = { error }
      return false
    }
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
    if (owner === undefined || unsubscribedReason(owner) === undefined) return
    if (owner.sessionID !== identity.id) return
    if (vars.connectionLost !== undefined || vars.connection.isClosed()) return
    const previous = owner.stopped
    if (!subscribeAgain(owner)) return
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

  function closeRelay(isPathMove = false): void {
    delivery.clearDeferredGap()
    answeredStreamID = undefined
    const owner = vars.relay
    if (owner === undefined) return
    const refusal = closedRelayRefusal()
    vars.relay = undefined
    owner.subscription?.unsubscribe()
    owner.subscription = undefined
    const settling: Promise<void>[] = []
    for (const handoff of owner.handoffs) {
      if (isPathMove) handoff.replyOnClose = undefined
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
    vars.removals?.connected()
    registrations.register().catch((error: unknown) => {
      if (vars.shuttingDown) return
      sessionStderr(
        `envoy-channel: could not register again after a reconnect (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
      )
    })
  }

  const takeDeliveryAnswer = (sessionID: string, asked: Relay, result: SubscribeResult): void => {
    if (sessionID !== identity.id || vars.relay !== asked) return
    if (answeredStreamID !== undefined && result.delivery.stream_id !== answeredStreamID) {
      delivery.clearDeferredGap()
    }
    answeredStreamID = result.delivery.stream_id
    asked.delivery.answered(result.delivery)
  }

  const followedTopics: ChannelTopics = createChannelTopics(() => vars.connection)

  const setRelayFollowed = (delivery: ConsumerDelivery, topics: Iterable<string>): void => {
    const withheld = withheldRoleTopics({ vars, followedTopics })
    delivery.setFollowed([...topics, ...withheld])
  }

  const removalStays = (error: unknown): void =>
    sessionStderr(
      isBusUnanswered(error)
        ? `envoy-channel: the listener's message bus did not answer a request to drop a removed subscription from the registry — ${messageFor(error)}; the registry may already be without it, and the next heartbeat reconciles the registry and sets the consumer's filter to the topics it holds\n`
        : `envoy-channel: could not drop a removed subscription from the registry — ${messageFor(error)}; the next heartbeat reconciles it\n`,
    )

  const tellTakenWishes = async (
    sessionID: string,
    warnings?: readonly string[],
  ): Promise<void> => {
    const { recorded, takenWishes: taken } = vars
    if (recorded === undefined || taken?.sessionID !== sessionID) return
    vars.takenWishes = undefined
    const roles = heldRoles({ vars })
    const { keptBack, lines } = wishesOnRelay(
      taken.topics,
      (topic) =>
        controllerNoticeRole(topic) === undefined &&
        reachesPrivateStreamSubject(vars.directSubject, topic, roles),
      warnings,
    )
    if (lines.length === 0) return
    if (keptBack.length > 0) {
      for (const topic of keptBack) userTopics.delete(topic)
      followedTopics.unfollow(keptBack)
      const answered = answeredByListener(await recorded.read(), keptBack)
      if (answered !== undefined)
        await recorded.append([recorded.record("native-session", answered)])
    }
    const title = envoyNoticeText({ notice: "Envoy topic warnings" })
    await showNotice([title, ...lines].join("\n"), sessionID)
  }

  function unfollowRemovedTopics(topics: readonly string[]): void {
    dropFromTopicsAndRegistry(topics).catch(removalStays)
  }

  later.removalFollows = {
    turns: topicTurns,
    isFollowed: (topic) => userTopics.has(topic),
    isFollowedAfter: (topic, askedAt) =>
      topicForms(topic).some((form) => userTopics.has(form)) &&
      topicTurns.isFollowedAfter(topic, askedAt),
    inTurn: (_topics, ask) => serialized(ask),
    cleared: (topics) => refusalOf(ledger.released(topics)),
    async unfollow(topics) {
      try {
        return await unsubscribeExactly(topics)
      } catch (error) {
        removalStays(error)
        return unfollowRefusal(error)
      }
    },
    drop(topics) {
      for (const topic of topics) userTopics.delete(topic)
      dropFromTopics(topics)
    },
  }

  function dropFromTopics(topics: readonly string[]): void {
    if (topics.length === 0) return
    followedTopics.unfollow(topics)
    const { relay, unopened } = vars
    const left = registrationTopics(
      vars.directSubject,
      followedTopics.topics(),
      heldRoles({ vars }),
      userTopics.blockedPullRequestBases,
    )
    if (relay?.sessionID === identity.id) setRelayFollowed(relay.delivery, left)
    else if (unopened?.sessionID === identity.id) {
      for (const topic of topics) {
        if (!left.includes(topic)) delete unopened.snapshot.follows[topic]
      }
      savePosition(unopened, sessionStderr)
    }
  }

  const takeOverFollows = (topics: readonly string[], times: ReadonlyMap<string, number>): void => {
    for (const topic of topics) {
      userTopics.add(topic)
      followedTopics.follow(topic)
      const at = times.get(topic)
      if (at !== undefined) topicTurns.takeOver(topic, at)
    }
  }

  const endFollows = (topics: readonly string[]): void => {
    for (const topic of topics) userTopics.delete(topic)
    dropFromTopics(topics)
    topicTurns.remove(noLongerFollowed(topics, (topic) => userTopics.has(topic)))
  }

  const takeSavedFollows = async (): Promise<string | undefined> => {
    const { stateWriter } = vars
    const takeChanges = stateWriter?.takeChanges
    if (vars.native?.stands() === true || takeChanges === undefined) return undefined
    if (vars.recorded?.hold.waiting()) return "this session's records do not answer yet"
    const began = topicTurns.newest()
    const askedAt = Date.now()
    const take: TakeFollows = ({ added, left: gone, leftAt, since, dated }) => {
      if (vars.stateWriter !== stateWriter || vars.ledgerBound !== identity.id)
        return { topics: [] }
      const relay = vars.relay?.sessionID === identity.id ? vars.relay.delivery : undefined
      const leaveOf = (topic: string) => leftAt.get(topic) ?? Number.NEGATIVE_INFINITY
      const askOf = (topic: string) => topicTurns.ownAskAt(topic, leaveOf(topic))
      const again = gone.filter(
        (topic) =>
          userTopics.has(topic) &&
          (topicTurns.isFollowedAgain(topic, began) ||
            (askOf(topic) ?? Number.NEGATIVE_INFINITY) >= leaveOf(topic)),
      )
      const askTimes = new Map(
        again.map((topic) => [
          topic,
          topicTurns.ownAskAt(topic, leftAt.get(topic) ?? Number.POSITIVE_INFINITY),
        ]),
      )
      const left = again.filter((topic) => leftAt.get(topic) !== undefined)
      relay?.unfollow(left)
      for (const topic of left) relay?.adoptFollows([topic], askTimes.get(topic) ?? askedAt)
      for (const base of added.blockedPullRequestBases ?? [])
        if (!again.includes(base)) userTopics.blockedPullRequestBases.add(base)
      endFollows(gone.filter((topic) => !again.includes(topic)))
      takeOverFollows(added.topics ?? [], since)
      const unopened = vars.unopened?.sessionID === identity.id ? vars.unopened : undefined
      for (const topic of [...(added.topics ?? []), ...dated].filter((each) =>
        userTopics.has(each),
      )) {
        const at = since.get(topic) ?? 0
        topicTurns.takeOver(topic, at)
        if (unopened !== undefined) {
          unopened.snapshot.follows[topic] = Math.min(unopened.snapshot.follows[topic] ?? at, at)
        }
        relay?.adoptFollows([topic], at)
        relay?.dateFollow(topic, at)
      }
      userTopics.ask(added.asked ?? [])
      void ledger.followedChanged()
      return {
        topics: again,
        asked: userTopics.asked().filter((topic) => again.includes(topic)),
        askedAt: askTimes,
      }
    }
    return await Promise.race([
      takeChanges(take).then(() => undefined, messageFor),
      vars.saveRefused.promise,
      vars.sessionLeft.promise.then(() => "this session was left"),
    ])
  }

  function dropFromTopicsAndRegistry(
    topics: readonly string[],
    unregistered: readonly string[] = topics,
    exactShortKeys: readonly string[] = [],
    closeSaved?: Promise<void>,
  ): Promise<void> {
    dropFromTopics(topics)
    topicTurns.remove(topics)
    if (unregistered.length === 0 && exactShortKeys.length === 0) return Promise.resolve()
    const sessionID = identity.id
    const send = () =>
      serialized(() => {
        if ((closeSaved !== undefined || exactShortKeys.length > 0) && identity.id !== sessionID) {
          throw new LoggableError("the session changed before unsubscribing")
        }
        const followed = new Set(followedTopics.topics())
        const released = noLongerFollowed(
          closeSaved === undefined ? expandSubscriptionTopics(unregistered) : unregistered,
          (topic) => followed.has(topic),
        )
        return releaseAtListener(released, exactShortKeys)
      })
    return closeSaved === undefined ? send() : closeSaved.then(send)
  }

  async function unsubscribeExactly(
    topics: readonly string[],
    exactShortKeys: readonly string[] = [],
  ): Promise<UnfollowAnswer> {
    if (vars.replaced) return "unanswered"
    const client = registry()
    if (client === undefined) return "unanswered"
    const observed = vars.shortRegistryKeys
    await client.unsubscribe({
      sessionID: identity.id,
      topics,
      exactTopics: true,
      ...(observed === undefined ? {} : { shortRegistryKeys: observed }),
      ...(exactShortKeys.length === 0 ? {} : { exactShortKeys }),
      clientInstanceID: options.clientInstanceID,
    })
    for (const topic of topics) observed?.delete(topic)
    for (const key of exactShortKeys) observed?.delete(normalizeSubscriptionTopic(key))
    return "committed"
  }

  async function releaseAtListener(
    topics: readonly string[],
    exactShortKeys: readonly string[] = [],
    settledShortKeys = exactShortKeys,
  ): Promise<void> {
    const { answer } = await removeTopics(topicTurns, {
      topics,
      shortKeys: exactShortKeys,
      isFollowed: (topic) => userTopics.has(topic),
      send: (left) => unsubscribeExactly(left, exactShortKeys),
      cleared: (left) => refusalOf(ledger.released(left)),
    })
    if (answer === "committed" && settledShortKeys.length > 0) {
      await refusalOf(ledger.released([], settledShortKeys))
    }
  }

  const registry = (): SessionRegistry | undefined =>
    vars.native === undefined || vars.native.relay()?.sessionId === identity.id
      ? options.client
      : vars.native.registry()
  const withoutPath = (): LoggableError => vars.native?.noPathYet() ?? noPathYet(undefined)
  const registryOrNone = (): SessionRegistry =>
    registry() ?? noPathRegistry(options.client, withoutPath)
  const inboundOutage = inboundUnavailableWithTopics(
    (outage, telling) => {
      const { line } = INBOUND_UNAVAILABLE_LINES[outage.kind]
      const retrying = registrations.retryingText(UNREACHED_RETRY_TEXT)
      sessionStderr(line(outage.why, retrying))
      if (outage.kind === "github_withheld") {
        const text = inboundUnavailableNoticeText(outage, retrying)
        const display =
          options.githubWithheldViaNotifier === true
            ? options.notifier.notification({
                content: text,
                session: identity.id,
                status: true,
                githubWithheld: true,
              })
            : writeSessionNotice(sessionNoticeFile(options.stateDirectory, identity.id), text)
        display.catch((noticeError: unknown) => {
          telling.rearm()
          sessionStderr(
            `envoy-channel: the session could not be told that GitHub topics were withheld — ${messageFor(noticeError)}\n`,
          )
        })
      }
    },
    {
      restored: (ended) => {
        const { line } = INBOUND_RESTORED_LINES[ended.kind]
        sessionStderr(line)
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
  later.restoreFollows = async (session, follows) => {
    const requireHere = () => {
      if (identity.id !== session || vars.shuttingDown || vars.replaced)
        throw new LoggableError("the session left before restoring its follows")
    }
    requireHere()
    const unread = await takeSavedFollows()
    if (unread !== undefined) throw new LoggableError(unread)
    requireHere()
    const kept = follows.filter(({ topic }) => !userTopics.blockedPullRequestBases.has(topic))
    const fresh = kept.filter(({ topic }) => !userTopics.has(topic))
    for (const { topic, askedAt } of fresh) {
      userTopics.add(topic)
      followedTopics.follow(topic)
      topicTurns.follow([topic], askedAt ?? 0, topicTurns.newest())
      vars.relay?.delivery.adoptFollows([topic], askedAt ?? 0)
    }
    userTopics.ask(kept.filter(({ named }) => named === true).map(({ topic }) => topic))
    vars.native?.changed(
      kept.map(({ topic }) => topic),
      "follow",
    )
    if (!(await ledger.followedChanged())) throw new LoggableError(FOLLOW_NOT_SAVED)
    requireHere()
    await registrations.register()
    requireHere()
  }

  const stampSessionTitle = sessionTitleStamp({ options, identity, sessionStderr })

  const register = async (sent: RegistrationSend): Promise<SubscribeResult | undefined> => {
    if (vars.shuttingDown) return
    const { native } = vars
    const opening = vars.startOpening
    vars.startOpening = undefined
    const opens =
      native === undefined
        ? vars.relay?.sessionID !== identity.id && vars.connectionLost === undefined
        : !native.isOpen(identity.id)
    if (opens) {
      if (vars.handoffDeliveryPending) {
        await vars.followSession?.()
        if (vars.shuttingDown) return
      }
      try {
        await (opening ?? openDelivery())
      } catch (error) {
        if (!(error instanceof RecordsClosedError) && sent.counts()) inboundOutage.refused(error)
        throw error
      }
      if (vars.shuttingDown) return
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
    await takeSavedFollows()
    if (vars.shuttingDown) return
    const title = sessionTitleOf({ options, identity })
    stampSessionTitle(title)
    const sessionID = identity.id
    if (native !== undefined && vars.relay?.sessionID !== sessionID) {
      await native.register(() =>
        registrationTopics(
          vars.directSubject,
          followedTopics.topics(),
          heldRoles({ vars }),
          userTopics.blockedPullRequestBases,
        ),
      )
      if (native.stands() && sent.counts()) inboundOutage.accepted()
      return
    }
    let sentTopics: readonly string[] = []
    const lost = vars.connectionLost
    const relayMissing =
      lost !== undefined ? lostConnectionReason(lost) : unsubscribedReason(vars.relay)
    const asking =
      relayMissing === undefined && vars.relay?.sessionID === sessionID ? vars.relay : undefined
    return registerWithRelay({
      relay:
        asking === undefined
          ? undefined
          : {
              ...asking.delivery,
              setFollowed: (topics) => setRelayFollowed(asking.delivery, topics),
            },
      ...(relayMissing === undefined ? {} : { relayMissing }),
      ownAgentSubject: vars.directSubject,
      followed: () => followedTopics.topics(),
      roles: heldRoles({ vars }),
      blockedPullRequestBases: () => userTopics.blockedPullRequestBases,
      outage: inboundOutage,
      counts: sent.counts,
      send: (topics, deliveryRequest) => {
        sentTopics = topics
        return options.client.subscribe({
          sessionID,
          directory: identity.directory,
          topics,
          exactTopics: true,
          port: 0,
          title,
          capabilities: options.capabilities(),
          driving: false,
          selfSubscribed: true,
          clientInstanceID: options.clientInstanceID,
          plugin: { name: options.pluginName, version: options.pluginVersion },
          transcriptSources: options.transcriptSources(sessionID),
          delivery: deliveryRequest,
          fenced: sent.fenced,
        })
      },
      answered: (result) => {
        if (asking === undefined) return
        takeDeliveryAnswer(sessionID, asking, result)
        native?.answeredByListener(sentTopics)
        tellTakenWishes(sessionID, result.warnings).catch((error: unknown) => {
          sessionStderr(
            `envoy-channel: the session could not be told what became of a topic it followed — ${messageFor(error)}\n`,
          )
        })
      },
      drop: (topics, reason) => {
        if (identity.id !== sessionID) return
        refusedFollows.refuse(topics, reason)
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
    openRelay,
    subscribeAgain,
    resubscribeRelay,
    closeRelay,
    renewRelayEpoch,
    followedTopics,
    refusedFollows,
    takeSavedFollows,
    takeOverFollows,
    endFollows,
    dropFromTopicsAndRegistry,
    releaseAtListener,
    registry,
    registryOrNone,
    withoutPath,
    inboundOutage,
    registrations,
  }
}

type RelayPart = ReturnType<typeof installRelay>

function installRecordRestore(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart & TurnRestorePart,
  vars: ChannelSessionState,
  later: ChannelSessionLater,
) {
  const {
    identity,
    sessionStderr,
    showNotice,
    showStatus,
    ledger,
    userTopics,
    userFollows,
    userAskedFollows,
    topicTurns,
    endCardFollows,
    followAskedAt,
    restoreCardFollows,
    deliveryReply,
    tellAnswer,
    bridgeQueue,
    unreadPersonMessages,
    recordRuntimes,
    recordSteps,
    recordsEnd,
    restoreTurns,
  } = scope
  let recordsFailure: string | undefined
  const runningTurns = new Set<ActiveDelivery>()
  const outages = new Map<string, RecordsOutage>()
  let openedFor: string | undefined
  const outageOf = (sessionId: string, removalLoses: string | undefined): RecordsOutage => {
    let outage = outages.get(sessionId)
    if (outage === undefined) {
      outage = recordsOutage({
        ...(removalLoses === undefined ? {} : { removalLoses }),
        show: (text, isOver, began) => {
          const line = { of: "records", session: sessionId, outage: began, isOver } as const
          showStatus(text, line).catch((error: unknown) => {
            sessionStderr(
              `envoy-channel: the session could not be told whether its records answer — ${messageFor(error)}\n`,
            )
          })
        },
        stopping: () => vars.shuttingDown || identity.id !== sessionId,
      })
      outages.set(sessionId, outage)
    }
    return outage
  }
  const openSavedFork = (): void => {
    later.registrations.register().catch((error: unknown) => {
      if (vars.shuttingDown) return
      sessionStderr(
        `envoy-channel: could not open the relay of a fork whose follows are saved now (${messageFor(error)}); ${later.registrations.retryingText("the next heartbeat retries")}\n`,
      )
    })
  }
  const recordsOf = (
    config: NonNullable<DispatchSessionOptions["hostRecords"]>,
    sessionId: string,
  ): { readonly file: string; readonly openRecords: OpenHostRecords } =>
    "open" in config
      ? { file: config.file(sessionId), openRecords: config.open }
      : {
          file: claudeHostRecordsFile(config.configDir, sessionId),
          openRecords: openClaudeRecords(config, options.stateDirectory, (reason) =>
            later.replaced(reason),
          ),
        }
  const openRuntimeOf = (sessionId: string): ClaudeRecordRuntime | undefined =>
    [...recordRuntimes].find(
      (runtime) => runtime.binding.sessionId === sessionId && !runtime.isClosed(),
    )
  const closedRecordOf = async (sessionId: string) => {
    if (options.hostRecords === undefined) return undefined
    const { file, openRecords } = recordsOf(options.hostRecords, sessionId)
    if (!existsSync(file)) return undefined
    const binding = { sessionId, journalId: sessionId }
    const found = await openRecords({
      binding,
      listenerTopics: async () => undefined,
      steps: recordSteps,
    })
    return found.kind === "found" ? { binding, records: found.value.records } : undefined
  }
  const recordOf = async (sessionId: string): Promise<OpenRecord | undefined> =>
    openRuntimeOf(sessionId) ?? (await closedRecordOf(sessionId))
  const takeCardsOfLeft = async (to: ClaudeRecordRuntime): Promise<void> => {
    if (options.notesEveryMove === true || vars.cameFrom === undefined) return
    const left = await readLeftSessions(options.stateDirectory, to.binding.sessionId)
    for (const sessionId of [...left].reverse()) {
      const open = openRuntimeOf(sessionId)
      if (open !== undefined) {
        await moveOwedCards(open, to)
        continue
      }
      const record = await closedRecordOf(sessionId)
      if (record === undefined) continue
      const from = createClaudeRecordRuntime(record)
      try {
        await moveOwedCards(from, to)
      } finally {
        await from.close()
      }
    }
  }
  const followRecords = (
    active: ClaudeRecordRuntime,
    view: RecordView,
    replay: ReplayStateFile,
    earlier?: Promise<void>,
  ): ReplayStateWriter => {
    const { sessionId } = active.binding
    const writer = claudeRecordStateWriter(active, replay, earlier)
    vars.replayWriters.set(sessionId, writer)
    vars.stateWriter = writer
    vars.removals?.end()
    const removalsEnd = new AbortController()
    const removals = createRemovals(
      {
        sessionID: sessionId,
        signal: AbortSignal.any([recordsEnd.signal, removalsEnd.signal]),
        dispatch: async (ms) => await options.dispatch?.(ms),
        followed: userTopics,
        ...later.removalFollows,
        async claim(request, isKept) {
          await ledger.followedChanged()
          return await writer.claimRemoval(request, isKept)
        },
        async takeOut(topics, named, askedAt) {
          userTopics.blockRemovedPullRequestBases(named, topics, askedAt)
          later.removalFollows.drop(topics)
          await ledger.followedChanged(topics)
        },
        save: async (removal) => {
          await active.append([active.record("removal", removal)])
        },
        tell: (text) => showNotice(text, undefined, sessionId),
        log: (line) => sessionStderr(`envoy-channel: ${line}\n`),
      },
      savedRemovals(view),
    )
    vars.removals = { ...removals, end: () => removalsEnd.abort() }
    return writer
  }
  const heldMessagesOf = heldMessagesOfSessions()
  const restoreRecords = async (
    config: NonNullable<DispatchSessionOptions["hostRecords"]>,
    sessionId: string,
  ): Promise<RestoredFollows | undefined> => {
    const binding = { sessionId, journalId: sessionId }
    const left = vars.replayWriters.get(sessionId)
    if (openedFor !== sessionId) outages.get(sessionId)?.sessionChanged()
    openedFor = sessionId
    const outage = outageOf(sessionId, "open" in config ? config.removalLoses : undefined)
    const { file, openRecords } = recordsOf(config, sessionId)
    const store = createStoreHold({
      awaitRetry: (reason) => Promise.reject(new RecordsRefusedError(reason)),
      refused: (answer, askedAt) => outage.openRefused(answer, file, askedAt),
    })
    const open = async () => {
      const found = await store.ask(
        () =>
          openRecords({
            binding,
            listenerTopics: async () =>
              (await options.client.getInterest(sessionId).catch(undefinedOnNotFound))?.topics,
            steps: recordSteps,
          }),
        (work) => untilAborted(work, recordsEnd.signal),
      )
      if (found.kind === "found") return found.value
      throw new Error("the records did not initialize")
    }
    let opened: Awaited<ReturnType<typeof open>>
    try {
      opened = await open()
    } catch (error) {
      const reason = messageFor(error)
      if (recordsFailure !== reason) {
        sessionStderr(`envoy-channel: durable delivery is disconnected — ${reason}\n`)
      }
      recordsFailure = reason
      if (!(error instanceof RecordsRefusedError)) {
        outage.openRefused({ kind: "unavailable", reason }, file)
      }
      throw new RecordsClosedError(reason)
    }
    recordsFailure = undefined
    outage.answered()
    if (vars.shuttingDown) return undefined
    const knowsTakes = "open" in config && config.knowsTakes === true
    const active: ClaudeRecordRuntime = createClaudeRecordRuntime({
      binding,
      records: opened.records,
      opened: opened.view,
      endPullRequestFollows: (topics, issuedAt, isPending) =>
        endCardFollows(topics, issuedAt, sessionId, true, true, isPending),
      restorePullRequestFollows: (topics) => restoreCardFollows(sessionId, topics),
      knowsTakes,
      starters: commandStarters,
      held: heldMessagesOf({
        sessionID: sessionId,
        dispatch: async (ms) => await options.dispatch?.(ms),
        log: (message, { error }) => sessionStderr(`${message} — ${String(error)}\n`),
      }),
      log: (line) => sessionStderr(`envoy-channel: ${line}\n`),
      refused: (answer, askedAt) => {
        const isOpen = vars.recorded?.binding.sessionId === sessionId
        if (isOpen && vars.isForkUnsaved) outage.openRefused(answer, file, askedAt)
        else outage.refused(answer, file, askedAt)
        if (!isOpen) return
        vars.saveRefused.resolve(answer.reason)
        vars.saveRefused = Promise.withResolvers<string>()
      },
      answered: () => {
        outage.answered()
        if (vars.recorded === active && vars.isForkUnsaved) openSavedFork()
      },
      tell: (notice, named) => tellAnswer(notice, sessionId, named),
      ...(options.clockOffset === undefined ? {} : { clockOffset: options.clockOffset }),
      ...("isLost" in config && config.isLost !== undefined ? { isLost: config.isLost } : {}),
    })
    let view = opened.view
    try {
      const asked = left === undefined ? options.askedFile : undefined
      vars.areTopicsUnread = asked !== undefined
      const isListNew = await takeFollowsOfEnvoyAgent(view, {
        file: asked,
        session: sessionId,
        row: async () =>
          (await options.client.getInterest(sessionId).catch(undefinedOnNotFound))?.topics,
        save: async (follows) => {
          await active.append([active.record("follow-change", follows)])
        },
        log: (message, error) =>
          sessionStderr(`envoy-channel: ${message} (${messageFor(error)})\n`),
      })
      if (isListNew) view = await active.read()
      vars.areTopicsUnread = false
    } catch (error) {
      throw new RecordsClosedError(messageFor(error))
    }
    if (vars.shuttingDown) return undefined
    vars.recorded = active
    recordRuntimes.add(active)
    const untoldHost: UntoldWithdrawalsHost = {
      sessionId,
      dispatch: async (ms) => await options.dispatch?.(ms),
      isCommand: isCommandBody,
      tell: (target, notice) => deliveryReply(target, { error: notice }, sessionId),
      save: active.complete,
      failed: (messageId, error) =>
        sessionStderr(
          `envoy-channel: could not settle what the person of message ${messageId} heard of a Stop — ${messageFor(error)}\n`,
        ),
    }
    vars.tellUntold =
      vars.native === undefined
        ? untoldWithdrawals(opened.view, active.now(), untoldHost)
        : untoldStops({
            ...untoldHost,
            view: active.read,
            now: active.now,
            wasUnnamed: (person) => vars.native?.wasUnnamed(person) ?? false,
            notKnown: CLAUDE_STOP_NOT_KNOWN,
          })
    vars.recordDelivery = createClaudeRecordDelivery({
      identity,
      runtime: () => active,
      notifier: options.notifier,
      router: () => vars.recordRouting?.router,
      reply: deliveryReply,
      ...(options.dispatch === undefined ? {} : { dispatch: options.dispatch }),
      ...(options.deliveryWritten === undefined
        ? {}
        : { deliveryWritten: options.deliveryWritten }),
      bridgeQueue,
      ...(unreadPersonMessages === undefined ? {} : { unreadPersonMessages }),
      stderr: sessionStderr,
      stopping: () => vars.shuttingDown || vars.recorded !== active,
      waits: outage.waits,
      runningTurns,
      endsOnNative: (identity) => vars.native?.untilEnded(identity),
      markStarted: (attemptKey) =>
        markCommandStarted(userTurnStateFile(options.stateDirectory, sessionId), attemptKey),
      follows: userFollows,
      askedFollows: userAskedFollows,
      followAskedAt,
      followedAfter: topicTurns.isFollowedAfterClose,
    })
    await restoreTurns()
    const { cleared } = vars
    vars.cleared = undefined
    if (cleared !== undefined || (left === undefined && vars.cameFrom !== undefined)) {
      const { recordDelivery } = vars
      const moving = (
        cleared === undefined ? takeCardsOfLeft(active) : moveOwedCards(cleared.records, active)
      )
        .catch((error: unknown) =>
          sessionStderr(
            `envoy-channel: could not take the open cards of the cleared session along; they show when it is resumed - ${messageFor(error)}\n`,
          ),
        )
        .finally(cleared?.moved)
      const isLate = await Promise.race([
        moving.then(() => false),
        delay(CLEARED_CARDS_MS, true, { ref: false }),
      ])
      if (isLate) void moving.then(() => recordDelivery?.showOwed()).catch(() => undefined)
    }
    const replay = { ...claudeRecordReplay(view), ...left?.state() }
    followRecords(active, view, replay, left?.idle())
    return replay
  }

  return { followRecords, recordOf, restoreRecords }
}

type RecordRestorePart = ReturnType<typeof installRecordRestore>

function installDeliveryOpening(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart & RelayPart & RecordRestorePart,
  vars: ChannelSessionState,
  later: ChannelSessionLater,
) {
  const {
    identity,
    userTopics,
    topicTurns,
    sessionStderr,
    refusalOf,
    ledger,
    openRelay,
    followedTopics,
    takeSavedFollows,
    releaseAtListener,
    restoreRecords,
  } = scope
  const restoreReplay = async (sessionId: string): Promise<RestoredFollows> => {
    const unsaved = vars.replayWriters.get(sessionId)
    if (unsaved !== undefined) {
      vars.stateWriter = unsaved
      return unsaved.state()
    }
    const file = replayStateFile(options.stateDirectory, sessionId)
    const replay = await readReplayState(file).catch((error: unknown): ReplayStateFile => {
      sessionStderr(
        `envoy-channel: could not read the delivery state (${messageFor(error)}); this session's record starts over\n`,
      )
      return { ledger: [] }
    })
    const writer = replayStateWriter(file, replay)
    vars.replayWriters.set(sessionId, writer)
    vars.stateWriter = writer
    for (const evidence of replay.pullRequestChecks ?? [])
      restorePullRequestChecksEvidence(pullRequestMemoryOf(sessionId), evidence)
    return replay
  }

  const restoreDelivery = async (): Promise<RestoredDelivery | undefined> => {
    const sessionID = identity.id
    if (vars.unopened?.sessionID === sessionID) return vars.unopened
    const replay =
      options.hostRecords === undefined
        ? await restoreReplay(sessionID)
        : await restoreRecords(options.hostRecords, sessionID)
    if (replay === undefined || vars.stateWriter === undefined) return undefined
    ledger.restore(replay)
    vars.ledgerBound = sessionID
    for (const base of replay.state?.blockedPullRequestBases ?? [])
      userTopics.blockedPullRequestBases.add(base)
    const restoredTopics = rememberedTopics(replay.state?.topics)
    for (const saved of withPullRequestFollowBases(
      restoredTopics,
      userTopics.blockedPullRequestBases,
    )) {
      const topic = normalizeSubscriptionTopic(saved)
      if (userTopics.has(topic)) continue
      userTopics.add(topic)
      followedTopics.follow(topic)
      const since = replay.consumer?.follows[saved] ?? 0
      topicTurns.follow([topic], since)
      const lastAskAt = replay.lastAskAt?.get(topic)
      if (lastAskAt !== undefined)
        topicTurns.follow([topic], Math.max(since, Math.min(lastAskAt, Date.now())))
    }
    userTopics.ask(replay.state?.asked ?? [])
    vars.unopened = {
      sessionID,
      state: vars.stateWriter,
      snapshot: consumerSnapshot(replay),
    }
    return vars.unopened
  }

  const registeredInterests = async () => {
    if (vars.shuttingDown) return undefined
    const registry = await options.client.getInterest(identity.id).catch(undefinedOnNotFound)
    const isListRead = (await takeSavedFollows()) === undefined
    if (vars.shuttingDown) return undefined
    const { topics, shortKeys } = registrySubscriptionTopics(registry?.topics)
    vars.shortRegistryKeys = shortKeys
    const state = ledger.state()
    const followed = new Set(followedTopics.topics())
    return {
      topics,
      isListRead,
      drifted: noLongerFollowed(topics, (topic) => followed.has(topic)).filter(
        (topic) => topic !== vars.directSubject && !topic.startsWith(ROLE_TOPIC_PREFIX),
      ),
      state,
      exactShortKeys: shortKeysForRetry(state.unreleasedShortKeys, shortKeys),
      shortReleases: shortKeys === undefined ? [] : expandSubscriptionTopics([...shortKeys.keys()]),
    }
  }

  const takeUnlistedWishes = async (): Promise<ReturnType<typeof unlistedWishes>> => {
    if (vars.recorded === undefined) return { follow: [], unfollow: [] }
    const view = await vars.recorded.read()
    const wishes = unlistedWishes(view)
    const { state, asked, lastAskAt } = savedFollows(view)
    for (const base of state?.blockedPullRequestBases ?? [])
      userTopics.blockedPullRequestBases.add(base)
    for (const topic of withPullRequestFollowBases(
      wishes.follow,
      userTopics.blockedPullRequestBases,
    )) {
      if (!userTopics.has(topic))
        topicTurns.follow([topic], Math.min(lastAskAt.get(topic) ?? 0, Date.now()))
      userTopics.add(topic)
      followedTopics.follow(topic)
    }
    userTopics.ask(asked)
    return wishes
  }

  const adoptRegisteredInterests = async (): Promise<void> => {
    const { follow, unfollow } = await takeUnlistedWishes()
    const registered = await registeredInterests()
    if (registered === undefined) return
    if (follow.length > 0) vars.takenWishes = { sessionID: identity.id, topics: follow }
    const { topics, drifted, exactShortKeys, shortReleases, isListRead } = registered
    const state = {
      ...registered.state,
      unfollowed: [...(registered.state.unfollowed ?? []), ...unfollow],
    }
    const released =
      state.rowTaken && isListRead
        ? [...drifted, ...releasedOnResume(shortReleases, state, userTopics)]
        : releasedOnResume([...topics, ...shortReleases], state, userTopics)
    for (const topic of withPullRequestFollowBases(
      state.rowTaken ? [] : drifted.filter((topic) => !released.includes(topic)),
      userTopics.blockedPullRequestBases,
    )) {
      userTopics.add(topic)
      followedTopics.follow(topic)
      topicTurns.follow([topic], 0)
    }
    if (unfollow.length > 0) void ledger.followedChanged(unfollow)
    void ledger.rowTaken()
    topicTurns.remove(
      released.filter((topic) => !topicForms(topic).some((form) => userTopics.has(form))),
    )
    try {
      await releaseAtListener(released, exactShortKeys, state.unreleasedShortKeys)
    } catch (error) {
      process.stderr.write(
        `envoy-channel: could not release the topics this session unfollowed (${messageFor(error)}); the next heartbeat releases them\n`,
      )
    }
  }

  const openDelivery = async (): Promise<void> => {
    await vars.native?.settled(identity.id)
    const delivery = await restoreDelivery()
    if (delivery === undefined) return
    if (vars.isForkUnsaved) {
      const refusal = await refusalOf(ledger.followedChanged())
      if (refusal !== undefined) throw new RecordsClosedError(refusal)
      vars.isForkUnsaved = false
    }
    if (vars.native !== undefined && vars.recorded !== undefined) {
      await takeUnlistedWishes()
      await vars.recordDelivery?.showOwed()
      if (vars.shuttingDown) return
      vars.unopened = undefined
      vars.native.open(vars.recorded)
      void vars.recorded.displaysConfirmed().catch(() => undefined)
      return
    }
    if (options.hostRecords !== undefined) await adoptRegisteredInterests()
    if (vars.shuttingDown) return
    await vars.recordDelivery?.showOwed()
    if (vars.shuttingDown) return
    vars.unopened = undefined
    void vars.recorded?.displaysConfirmed().catch(() => undefined)
    void vars.tellUntold?.()
    if (
      options.hostRecords === undefined &&
      options.dispatch !== undefined &&
      vars.removals === undefined
    ) {
      const ending = new AbortController()
      const sessionID = identity.id
      const removals = createRemovals({
        sessionID,
        signal: ending.signal,
        dispatch: async (ms) => await options.dispatch?.(ms),
        followed: userTopics,
        ...later.removalFollows,
        async claim(request, isKept) {
          const writer = vars.stateWriter
          const now = Date.now()
          const retained =
            writer
              ?.state()
              .pullRequestCloses?.filter(
                (close) =>
                  close.merged !== true &&
                  close.restored !== true &&
                  (close.seenAt ?? close.issuedAt ?? close.at) + DELIVERY_DUPLICATE_WINDOW_MS > now,
              ) ?? []
          const at = request.askedAt
          const topics = userTopics
            .endedBy(request.topics)
            .filter(
              (topic) =>
                !isKept?.(topic) &&
                (at === undefined ||
                  !retained.some((close) => pullRequestFollowProtected(close, topic, at))),
            )
          const gone = new Set(topics)
          const retainedIds = new Set(retained.map(({ id }) => id))
          if (retained.length > 0 && topics.length > 0)
            await writer?.changePullRequestCloses?.((list) =>
              list.flatMap((close) => {
                if (!retainedIds.has(close.id)) return [close]
                const remaining = close.topics.filter((topic) => !gone.has(topic))
                return remaining.length === 0 ? [] : [{ ...close, topics: remaining }]
              }),
            )
          return { eventId: request.eventId, topics, state: "taken-out" }
        },
        async takeOut(topics, named, askedAt) {
          userTopics.blockRemovedPullRequestBases(named, topics, askedAt)
          later.removalFollows.drop(topics)
          await ledger.followedChanged(topics)
        },
        save: async () => undefined,
        tell: async (text) => scope.showNotice(text, undefined, sessionID),
        log: (line) => sessionStderr(`envoy-channel: ${line}\n`),
      })
      vars.removals = { ...removals, end: () => ending.abort() }
    }
    openRelay(
      delivery,
      followedTopics.topics().filter((topic) => topic !== vars.directSubject),
    )
    scope.retryLegacyCloses()
  }
  later.openDelivery = openDelivery

  return { registeredInterests, adoptRegisteredInterests, openDelivery }
}

interface RoleRequest {
  readonly role: string
  readonly sessionID: string
  readonly refuseMove: () => void
}

interface RoleMove extends RoleRequest {
  readonly file: string
  readonly leaves: LeftRole | undefined
  isGranted: boolean
  isLeftStanding: boolean
}

type RoleOutcome = "settled" | "pending" | "awaited"

function installRoleRecord(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart & RelayPart,
  vars: ChannelSessionState,
) {
  const { identity, serialized, sessionStderr, showNotice, followedTopics, deregister } = scope
  const { registry, registryOrNone: roles } = scope
  const writeRoleRecord = async (file: string, record: AskedRole): Promise<void> => {
    if (vars.shuttingDown) return
    await (options.writePersistedRole ?? writePersistedRole)(file, record)
  }

  const removeRoleRecord = async (file: string): Promise<void> => {
    if (vars.shuttingDown) return
    await rm(file, { force: true })
  }

  const dropRoleRecord = async (file: string): Promise<void> => {
    await removeRoleRecord(file).catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: could not remove the role record ${file} (${messageFor(error)})\n`,
      )
    })
  }

  let leftRole: string | undefined
  const awaitsRole = (role: string): boolean => {
    if (vars.cameFrom === undefined) return false
    const from = vars.roleTransferFrom ?? identity.id
    return sameRole(role, leftRole) || (from !== identity.id && sameRole(role, vars.heldRole))
  }
  const isToldByTransport = (role: string): boolean =>
    vars.native?.stands() === true && !awaitsRole(role)

  const endRoleWait = async (): Promise<void> => {
    const role = leftRole
    leftRole = undefined
    const kept = [vars.heldRole, requestedRole]
    if (role !== undefined && !kept.some((each) => sameRole(role, each))) {
      registry()?.giveUpClaim?.(role)
    }
    vars.roleAwaited = undefined
    if (vars.cameFrom === undefined) return
    vars.cameFrom = undefined
    const note = leftSessionFile(options.stateDirectory, identity.id)
    if (vars.native === undefined) await dropRoleRecord(note)
    else void vars.native.namesLeft(identity.id).then(() => dropRoleRecord(note))
  }

  const ownRecord = (role: string): RoleRecord => ({
    session_id: identity.id,
    role,
    client_instance_id: options.clientInstanceID,
  })

  const olderRecord = async (): Promise<
    { readonly file: string; readonly record: RoleRecord } | undefined
  > => {
    const file = roleStateFile(options.stateDirectory, vars.roleTransferFrom ?? identity.id)
    const record = await readPersistedRole(file).catch(undefinedOnUnparseable)
    if (record === undefined) return undefined
    const mayAct = mayActOnRoleRecord(
      record.client_instance_id,
      options.clientInstanceID,
      vars.heldRole !== undefined,
    )
    return mayAct ? { file, record } : undefined
  }

  const own = options.clientInstanceID
  const handBacks = createRoleHandBacks((release) => roles().unsubscribe(release))
  const claimEpochs = new Map<string, number | undefined>()
  const claimKey = (role: string, sessionID: string): string =>
    `${listenerRoleKey(role)}@${sessionID}`

  const beforeClaim = async (role: string, sessionID: string): Promise<void> => {
    await handBacks.settle(role, sessionID)
    claimEpochs.delete(claimKey(role, sessionID))
  }

  const askForRole = async (
    input: Omit<SetRoleInput, "clientInstanceID">,
  ): Promise<RoleClaimAnswer> => {
    const { role, sessionID } = input
    await beforeClaim(role, sessionID)
    const answer = await roles().setRole({ ...input, clientInstanceID: own })
    if (answer.claimed) claimEpochs.set(claimKey(role, sessionID), answer.holderEpoch)
    return answer
  }

  const leftFile = (): string => leftRolesFile(options.stateDirectory, identity.id)

  const readLeft = async (): Promise<readonly LeftRole[]> =>
    (await readLeftRoles(leftFile()).catch(undefinedOnUnparseable)) ?? []

  const writeLeft = async (left: readonly LeftRole[]): Promise<void> => {
    if (vars.shuttingDown) return
    await writeLeftRoles(leftFile(), left)
  }

  const roleToLeave = (
    role: string,
    askedBy: string | undefined,
    recorded: RoleRecord | undefined,
  ): LeftRole | undefined => {
    if (vars.heldRole !== undefined) {
      if (sameRole(vars.heldRole, role)) return undefined
      return {
        role: vars.heldRole,
        session_id: vars.roleTransferFrom ?? identity.id,
        left_by: options.clientInstanceID,
      }
    }
    if (recorded === undefined || sameRole(recorded.role, role)) return undefined
    return {
      role: recorded.role,
      session_id: recorded.session_id,
      left_by: recorded.client_instance_id === askedBy ? askedBy : undefined,
    }
  }

  const moveToRole = async (
    role: string,
    askedBy: string | undefined,
    isClaimed: boolean,
  ): Promise<string | undefined> => {
    const older = await olderRecord()
    const left = await readLeft()
    if (vars.shuttingDown) return undefined
    const leaves = roleToLeave(role, askedBy, older?.record)
    const others = left.filter((each) => !sameRole(each.role, role))
    if (leaves !== undefined) {
      await writeLeft([...others.filter((each) => !sameRole(each.role, leaves.role)), leaves])
    } else if (others.length < left.length) await writeLeft(others)
    const file = roleStateFile(options.stateDirectory, identity.id)
    await writeRoleRecord(
      file,
      isClaimed ? ownRecord(role) : { ...ownRecord(role), client_instance_id: askedBy },
    )
    if (leaves !== undefined) endRole({ identity, vars, followedTopics, role: leaves.role })
    if (isClaimed) holdRole({ identity, vars, followedTopics, role })
    else vars.heldRole = undefined
    if (older !== undefined && older.file !== file) await dropRoleRecord(older.file)
    return leaves?.role
  }

  let requestedRole: string | undefined
  let leftFailureReported = false
  const leftNotGiven = (error: unknown): false => {
    if (!leftFailureReported) {
      leftFailureReported = true
      sessionStderr(
        `envoy-channel: could not give back a role that this session left (${messageFor(error)}); retrying every heartbeat\n`,
      )
    }
    return false
  }

  const giveBack = async (left: LeftRole, isWanted: boolean): Promise<boolean> => {
    const { role, session_id: leftUnder, left_by: leftBy } = left
    if (leftBy === undefined) {
      if (leftUnder !== identity.id) return true
      if (await handBacks.settle(role, leftUnder)) return true
      const holding = await roles().getRole(role).catch(undefinedOnNotFound)
      if (holding?.holder !== leftUnder) return true
      if (vars.shuttingDown) return false
      const claim = await askForRole({ sessionID: leftUnder, role, soft: true })
      if (!claim.claimed) return claim.holder !== leftUnder
      logRoleClaimWarnings(warnOnStderr, role, leftUnder, claim.warnings)
    }
    for (const sessionID of isWanted ? [leftUnder] : new Set([leftUnder, identity.id])) {
      if (vars.shuttingDown) return false
      await handBacks.send({
        role,
        sessionID,
        leftBy: leftBy ?? own,
        epoch: (leftBy ?? own) === own ? claimEpochs.get(claimKey(role, sessionID)) : undefined,
      })
    }
    if (leftUnder === identity.id || leftBy !== own) return true
    if (vars.shuttingDown) return false
    await deregister(leftUnder)
    return true
  }

  const giveBackLeft = async (): Promise<void> => {
    if (vars.shuttingDown || registry() === undefined) return
    try {
      const left = await readLeftRoles(leftFile())
      if (left.length === 0) return
      const file = roleStateFile(options.stateDirectory, identity.id)
      const recorded = await readPersistedRole(file).catch(undefinedOnUnparseable)
      const wanted = [vars.heldRole, recorded?.role, requestedRole]
      const owed: LeftRole[] = []
      for (const each of left) {
        const isWanted = wanted.some((role) => sameRole(each.role, role))
        const stays = vars.shuttingDown || (isWanted && each.session_id === identity.id)
        const mayLand = each.until !== undefined && Date.now() < each.until
        const isGiven = !stays && (await giveBack(each, isWanted).catch(leftNotGiven))
        if (!isGiven || mayLand) owed.push(each)
      }
      if (owed.length < left.length) await writeLeft(owed)
      if (owed.length === 0) leftFailureReported = false
    } catch (error) {
      leftNotGiven(error)
    }
  }

  let restoredRole: string | undefined
  const holdsOwnRole = (): boolean => vars.heldRole !== undefined && vars.heldRole !== restoredRole

  const noteAskedRole = async (file: string, role: string): Promise<LeftRole | undefined> => {
    const earlier = await readAskedRole(file).catch(undefinedOnUnparseable)
    if (
      earlier !== undefined &&
      !sameRole(earlier.role, role) &&
      !sameRole(earlier.role, vars.heldRole) &&
      mayActOnRoleRecord(earlier.client_instance_id, own, holdsOwnRole())
    ) {
      const others = (await readLeft()).filter((each) => !sameRole(each.role, earlier.role))
      const owed: LeftRole = {
        role: earlier.role,
        session_id: earlier.session_id,
        left_by: earlier.client_instance_id === own ? own : undefined,
      }
      await writeLeft([...others, owed])
    }
    const leaves = roleToLeave(role, own, (await olderRecord())?.record)
    await writeRoleRecord(file, { ...ownRecord(role), leaves })
    requestedRole = role
    return leaves
  }

  const takeRole = async (role: string): Promise<void> => {
    if (vars.shuttingDown) return
    const isNew = !sameRole(role, vars.heldRole)
    await moveToRole(role, options.clientInstanceID, true)
    if (isNew) vars.registrationFailed = false
    vars.roleTransferFrom = undefined
    await endRoleWait()
    await giveBackLeft()
  }

  const checkMove = ({ role, sessionID, refuseMove }: RoleRequest): void => {
    if (vars.shuttingDown) throw new RoleClaimStoppingError(role)
    if (identity.id !== sessionID) {
      throw new Error(`the session changed before it got the role ${role}, so its own role stays`)
    }
    refuseMove()
  }

  let roleMoves: Promise<unknown> = Promise.resolve()
  let running: RoleMove | undefined

  const endOlderRegistration = async (older: string): Promise<void> => {
    await deregister(older).catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: could not end the registration of the older session ${older} (${messageFor(error)}); it stays until it lapses\n`,
      )
    })
  }

  const leaveClaimStanding = async (role: string, older: string): Promise<void> => {
    if (running?.sessionID === older && sameRole(running.role, role)) running.isLeftStanding = true
    const left = await readLeft()
    const others = left.filter((each) => !sameRole(each.role, role) || each.session_id !== older)
    if (others.length < left.length) await writeLeft(others)
  }

  const claimHeldRole = async (role: string, record?: RoleRecord): Promise<RoleClaimAnswer> => {
    const { clientInstanceID } = options
    const client = roles()
    const sessionID = identity.id
    const ask = (previousSessionID?: string): Promise<RoleClaimAnswer> =>
      askForRole({
        sessionID,
        role,
        soft: true,
        ...(previousSessionID === undefined ? {} : { previousSessionID }),
      })
    const answer = await ask(record?.session_id)
    if (answer.claimed || vars.shuttingDown || answer.holder === UNNAMED_HOLDER) return answer
    if (answer.holder === sessionID || answer.holder === record?.session_id) return answer
    const { holder, client_instance_id: heldBy } = await client.getRole(role)
    const standing: SetRoleResult = { claimed: false, holder }
    if (vars.shuttingDown || holder === sessionID || !heldBy) return standing
    if (heldBy !== clientInstanceID && heldBy !== record?.client_instance_id) return standing
    const moved = await ask(holder)
    if (vars.shuttingDown) return moved
    if (moved.claimed) await endOlderRegistration(holder)
    else if (moved.holder === holder) await leaveClaimStanding(role, holder)
    return moved
  }

  const rememberRole = async (
    role: string,
    isWanted?: () => boolean,
    holderEpoch?: number,
  ): Promise<void> => {
    claimEpochs.set(claimKey(role, running?.sessionID ?? identity.id), holderEpoch)
    if (running === undefined) return await takeRole(role)
    running.isGranted = true
    checkMove(running)
    if (isWanted?.() === false) throw new Error(`nothing waits for the role ${role} any more`)
    await takeRole(role)
    if (vars.shuttingDown) throw new RoleClaimStoppingError(role)
  }

  const endFailedMove = async (move: RoleMove, error: unknown): Promise<void> => {
    const { file, role, sessionID, leaves, isGranted, isLeftStanding } = move
    requestedRole = undefined
    if (vars.shuttingDown) return
    const isOwed = !isLeftStanding && (isGranted || roleClaimMayLand(error))
    const isSessionLeft = identity.id !== sessionID
    if (isOwed && (isSessionLeft || !sameRole(role, vars.heldRole))) {
      const owed: LeftRole = {
        role,
        session_id: sessionID,
        left_by: options.clientInstanceID,
        until: isGranted ? undefined : Date.now() + LATE_ROLE_CLAIM_MS,
      }
      try {
        const others = (await readLeft()).filter(
          (each) => !sameRole(each.role, role) && !sameRole(each.role, leaves?.role),
        )
        await writeLeft([...others, owed])
      } catch (failure) {
        sessionStderr(
          `envoy-channel: could not save that the role ${role} is to be given back (${messageFor(failure)}); its request stays noted\n`,
        )
        return
      }
    }
    await dropRoleRecord(file)
    if (isGranted || isSessionLeft) await giveBackLeft()
  }

  const moveRole = <Answer>(
    request: RoleRequest,
    claim: (released?: string) => Promise<Answer>,
  ): Promise<Answer> => {
    const answer = roleMoves.then(async (): Promise<Answer> => {
      const file = askedRoleFile(options.stateDirectory, request.sessionID)
      const leaves = await serialized(async () => {
        checkMove(request)
        return await noteAskedRole(file, request.role)
      })
      const move: RoleMove = { ...request, file, leaves, isGranted: false, isLeftStanding: false }
      running = move
      try {
        await beforeClaim(request.role, request.sessionID)
        const claimed = await claim(leaves?.role)
        requestedRole = undefined
        await dropRoleRecord(file)
        return claimed
      } catch (error) {
        await serialized(() => endFailedMove(move, error))
        throw error
      } finally {
        running = undefined
      }
    })
    roleMoves = answer.catch(() => undefined)
    return answer
  }

  const tellOfRole = (role: string, text: string, sessionID: string): void => {
    showNotice(text, undefined, sessionID).catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: the session could not be told about the role ${role} — ${messageFor(error)}\n`,
      )
    })
  }

  const dropLostRole = async (role: string, file: string): Promise<void> => {
    if (sameRole(role, vars.heldRole)) vars.heldRole = undefined
    endRole({ identity, vars, followedTopics, role })
    await dropRoleRecord(file)
  }

  const loseRole = async (role: string, holder: string, file: string): Promise<void> => {
    const sessionID = identity.id
    const isTold = isToldByTransport(role)
    await dropLostRole(role, file)
    if (isTold) return
    tellOfRole(role, lostRoleText(role, holder), sessionID)
  }

  const returnToLeftRole = async ({ role, leaves }: AskedRole): Promise<void> => {
    const older = await olderRecord()
    if (older === undefined || !sameRole(older.record.role, role)) return
    if (leaves === undefined) return await dropLostRole(role, older.file)
    await writeRoleRecord(older.file, {
      session_id: leaves.session_id,
      role: leaves.role,
      client_instance_id: leaves.left_by,
    })
  }

  let toldRole: string | undefined
  const claimAskedRole = async (askedBy: string): Promise<"settled" | "pending" | undefined> => {
    const file = askedRoleFile(options.stateDirectory, askedBy)
    const asked = await readAskedRole(file)
    if (vars.shuttingDown) return "pending"
    if (
      asked === undefined ||
      asked.client_instance_id === options.clientInstanceID ||
      !mayActOnRoleRecord(asked.client_instance_id, options.clientInstanceID, holdsOwnRole())
    ) {
      return undefined
    }
    if (registry() === undefined) return "pending"
    const { role } = asked
    const sessionID = identity.id
    const claim = await askForRole({
      sessionID,
      role,
      soft: true,
      previousSessionID: asked.session_id,
    })
    if (vars.shuttingDown) return "pending"
    if (!claim.claimed && claim.holder !== sessionID) {
      if (!isToldByTransport(role)) {
        tellOfRole(
          role,
          `This session asked for the role ${role} just before Envoy's plugin stopped, and does not have it: ${claim.holder} holds it.`,
          sessionID,
        )
      }
      await returnToLeftRole(asked)
      await removeRoleRecord(file)
      return undefined
    }
    if (claim.claimed) logRoleClaimWarnings(warnOnStderr, role, sessionID, claim.warnings)
    const left = await moveToRole(role, asked.client_instance_id, claim.claimed)
    const released = left ?? asked.leaves?.role
    if (released !== undefined && toldRole !== role) {
      toldRole = role
      const text = heldRoleText(role, released)
      const { tellGrant } = roles()
      if (tellGrant === undefined) tellOfRole(role, text, sessionID)
      else tellGrant(role, text)
    }
    if (!claim.claimed) return "pending"
    await removeRoleRecord(file)
    return "settled"
  }

  const restoreRole = async (previousSessionID: string): Promise<RoleOutcome> => {
    const holdsRole = holdsOwnRole()
    const restoreHeld = async (): Promise<RoleOutcome> => {
      try {
        return await restoreHeldRole(previousSessionID)
      } finally {
        restoredRole = holdsRole ? undefined : vars.heldRole
      }
    }
    let settled: RoleOutcome | undefined
    try {
      settled = await claimAskedRole(previousSessionID)
    } catch (error) {
      await restoreHeld()
      throw error
    }
    settled ??= await restoreHeld()
    if (settled === "settled") restoredRole = undefined
    return settled
  }

  const waitForRole = (role: string, from: string, holder: string): "awaited" => {
    const { since, isTold } = vars.roleAwaited ?? { since: Date.now(), isTold: false }
    const isToBeTold = !isTold && Date.now() - since > ROLE_CLAIM_WAIT_MS
    if (isToBeTold) tellOfRole(role, lostRoleText(role, holder), identity.id)
    vars.roleAwaited = { role, from, since, isTold: isTold || isToBeTold }
    return "awaited"
  }

  const restoreHeldRole = async (
    previousSessionID: string,
    awaitedRole?: string,
  ): Promise<RoleOutcome> => {
    const previousFile = roleStateFile(options.stateDirectory, previousSessionID)
    const persisted = await readPersistedRole(previousFile)
    if (vars.shuttingDown) return "pending"
    if (persisted === undefined) return "settled"
    if (awaitedRole !== undefined && !sameRole(persisted.role, awaitedRole)) return "settled"
    if (registry() === undefined) return "pending"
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
    const isNative = vars.native?.stands() === true
    const isLeft = vars.cameFrom !== undefined && persisted.session_id !== sessionID
    if (isLeft) leftRole = persisted.role
    const claim = await claimHeldRole(persisted.role, persisted)
    if (vars.shuttingDown) return "pending"
    if (!claim.claimed) {
      const { holder } = claim
      if (holder === sessionID) return "pending"
      const isUnnamed = isNative && holder === UNNAMED_HOLDER
      if (isLeft && (isUnnamed || holder === persisted.session_id)) {
        if (sameRole(persisted.role, vars.heldRole)) {
          vars.heldRole = undefined
          endRole({ identity, vars, followedTopics, role: persisted.role })
        }
        const named = isUnnamed ? holder : previousSessionID
        return waitForRole(persisted.role, previousSessionID, named)
      }
      if (holder !== persisted.session_id) await loseRole(persisted.role, holder, previousFile)
      return "settled"
    }
    logRoleClaimWarnings(warnOnStderr, persisted.role, sessionID, claim.warnings)
    holdRole({ identity, vars, followedTopics, role: persisted.role })
    const currentFile = roleStateFile(options.stateDirectory, identity.id)
    await writeRoleRecord(currentFile, ownRecord(persisted.role))
    if (previousFile !== currentFile) await removeRoleRecord(previousFile)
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
    const client = registry()
    if (client === undefined) return
    if (vars.native !== undefined && vars.roleTransferFrom !== undefined) return
    const role = vars.heldRole
    const holding = await client.getRole(role).catch(undefinedOnNotFound)
    if (vars.shuttingDown) return
    if (roleHeldBy(holding, identity.id, options.clientInstanceID)) {
      await refreshRoleRecord()
      if (afterOutage && !vars.shuttingDown) fireRegained(role, "reregistered")
      return
    }
    const sessionID = identity.id
    const result = await claimHeldRole(role)
    if (vars.shuttingDown) return
    if (!result.claimed) {
      const { holder } = result
      if (holder === sessionID) await refreshRoleRecord()
      else await loseRole(role, holder, roleStateFile(options.stateDirectory, sessionID))
      return
    }
    logRoleClaimWarnings(warnOnStderr, role, sessionID, result.warnings)
    fireRegained(role, "reclaimed")
  }

  const hasRoleRecord = async (sessionId: string): Promise<boolean> => {
    const { stateDirectory } = options
    const recorded = await readPersistedRole(roleStateFile(stateDirectory, sessionId))
    if (recorded !== undefined) return true
    return (await readAskedRole(askedRoleFile(stateDirectory, sessionId))) !== undefined
  }

  const threadsLeft = async (left: string): Promise<readonly string[]> => {
    const threads: string[] = []
    let thread: string | undefined = left
    while (thread !== undefined && !threads.includes(thread)) {
      threads.push(thread)
      if (vars.cameFrom === undefined || (await hasRoleRecord(thread))) break
      thread = await readLeftSession(options.stateDirectory, thread)
    }
    return threads
  }

  const leftSession = async (): Promise<string | undefined> => {
    const { cameFrom: left } = vars
    if (left === undefined) return undefined
    if (vars.heldRole !== undefined) {
      await endRoleWait()
      return undefined
    }
    const { hostRecords } = options
    if (hostRecords !== undefined && "leaves" in hostRecords) {
      for (const thread of await threadsLeft(left)) {
        const recorded = await readPersistedRole(roleStateFile(options.stateDirectory, thread))
        await hostRecords.leaves?.(thread, identity.id, recorded?.role)
      }
    }
    return left
  }

  const askAwaitedRole = async ({ role, from, isTold }: AwaitedRole): Promise<RoleOutcome> => {
    const outcome = await restoreHeldRole(from, role)
    if (isTold && sameRole(role, vars.heldRole)) {
      tellOfRole(role, heldRoleText(role, undefined), identity.id)
    }
    return outcome
  }

  const restoreFrom = async (from: string): Promise<RoleOutcome> => {
    const source = (await threadsLeft(from)).at(-1) ?? from
    const outcome = await restoreRole(source)
    const left = outcome === "settled" && from === identity.id ? await leftSession() : undefined
    vars.roleTransferFrom = outcome === "pending" ? source : left
    return left === undefined ? outcome : await restoreFrom(left)
  }

  const transferRole = async (): Promise<void> => {
    const { roleTransferFrom: from, roleAwaited: awaited } = vars
    if (from === undefined && awaited === undefined) return
    try {
      let outcome: RoleOutcome | undefined
      if (from !== undefined) outcome = await restoreFrom(from)
      else if (awaited !== undefined) outcome = await askAwaitedRole(awaited)
      if (outcome === "settled") await endRoleWait()
      vars.roleTransferFailureReported = false
    } catch (error) {
      if (!vars.roleTransferFailureReported) {
        vars.roleTransferFailureReported = true
        sessionStderr(
          `envoy-channel: could not take back the role held by ${from ?? awaited?.from} (${messageFor(error)}); retrying every heartbeat\n`,
        )
      }
    }
  }

  return {
    rememberRole,
    moveRole,
    giveBackLeft,
    restoreRole,
    leftSession,
    reassertRole,
    transferRole,
    awaitsRole,
  }
}

type RoleRecordPart = ReturnType<typeof installRoleRecord>

interface RoleTransferContext {
  readonly vars: Pick<ChannelSessionState, "roleTransferFrom" | "roleAwaited">
  readonly previous: string
}

function noteRoleTransfer(context: RoleTransferContext): void {
  const { vars, previous } = context
  vars.roleTransferFrom ??= previous
  vars.roleAwaited = undefined
}

function installSessionAdoption(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart & TurnRestorePart & RelayPart,
  vars: ChannelSessionState,
) {
  const {
    identity,
    userTopics,
    retireRecords,
    handoffFile,
    sessionBefore,
    deregister,
    restoreTurns,
    closingRelays,
    closeRelay,
    followedTopics,
    inboundOutage,
    ledger,
    topicTurns,
  } = scope
  const adoptHandoff = async (): Promise<string | undefined> => {
    if (handoffFile === undefined) return undefined
    const next = await readSessionHandoff(handoffFile)
    if (next === undefined || next === identity.id) return undefined
    const { native } = vars
    if (native === undefined && vars.connectionLost !== undefined) return undefined
    const previous = identity.id
    const { hostRecords } = options
    if (hostRecords !== undefined && "leaves" in hostRecords) {
      await hostRecords.leaves?.(previous, next, vars.heldRole)
    }
    const isEnded =
      native !== undefined && (await options.native?.startsNew?.(previous, next)) === true
    const isResumed = vars.sessionEnd !== undefined && vars.sessionEnd !== "clear"
    const cameFrom = isResumed ? undefined : await sessionBefore(next)
    const isFork = (await readForkedFrom(handoffFile, next)).includes(previous)
    const nextSubject = legacyAgentSubject(next)
    followedTopics.follow(nextSubject)
    try {
      if (native === undefined) {
        await withTimeout(
          vars.connection.flush(),
          options.handoffFlushTimeoutMs ?? HANDOFF_FLUSH_TIMEOUT_MS,
          "flushing NATS",
        )
      }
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
    const leaving = vars.recorded
    leaving?.held?.end()
    const leavingState = vars.stateWriter
    void ledger.leave()
    if (!isFork) {
      userTopics.clear()
      topicTurns.forgetFollowTimes()
    }
    vars.isForkUnsaved = isFork
    followedTopics.unfollow([])
    for (const topic of [nextSubject, ...userTopics]) followedTopics.follow(topic)
    vars.unopened = undefined
    vars.ledgerBound = undefined
    vars.sessionLeft.resolve()
    vars.sessionLeft = Promise.withResolvers<void>()
    vars.stateWriter = undefined
    if (options.hostRecords !== undefined) {
      vars.recorded = undefined
      vars.recordDelivery = undefined
      vars.tellUntold = undefined
      vars.removals?.end()
      vars.removals = undefined
    }
    const moved = Promise.withResolvers<void>()
    const isCleared =
      vars.sessionEnd === "clear" || (options.notesEveryMove !== true && cameFrom === previous)
    vars.resumed = isResumed ? next : undefined
    if (!isCleared) {
      vars.cleared?.moved()
      vars.cleared = undefined
    }
    if (isCleared && leaving !== undefined) {
      vars.cleared = { records: leaving, moved: moved.resolve }
    } else moved.resolve()
    vars.sessionEnd = undefined
    identity.set(next)
    vars.cameFrom = cameFrom
    inboundOutage.sessionChanged()
    noteRoleTransfer({ vars, previous })
    vars.shortRegistryKeys = undefined
    if (native !== undefined) options.native?.useStream(NO_CONNECTION)
    options.adopted?.(previous, next)
    vars.directSubject = nextSubject
    closeRelay()
    if (native !== undefined) {
      vars.connection = NO_CONNECTION
      vars.connectionLost = undefined
    } else vars.handoffDeliveryPending = true
    const retire = (): void => {
      if (leaving === undefined) return
      void Promise.resolve(closingRelays.get(previous)?.closed)
        .then(() => leavingState?.idle())
        .then(() => moved.promise)
        .then(() => retireRecords(leaving))
        .catch(() => retireRecords(leaving))
    }
    if (native === undefined) retire()
    else native.leave(isCleared || isEnded ? { role: vars.heldRole } : undefined, retire)
    const left = vars.replayWriters.get(previous)
    void left?.idle().then(() => {
      if (vars.stateWriter === left || vars.replayWriters.get(previous) !== left) return
      vars.replayWriters.delete(previous)
    })
    if (!closingRelays.has(previous)) forgetBrokerSession(previous)
    await restoreTurns()
    return previous
  }

  return { adoptHandoff }
}

interface StartRoleContext {
  readonly identity: Pick<SessionIdentity, "id">
  readonly vars: Pick<ChannelSessionState, "roleTransferFrom" | "roleTransferFailureReported">
  readonly restoreRole: RoleRecordPart["restoreRole"]
  readonly leftSession: RoleRecordPart["leftSession"]
  readonly sessionStderr: (line: string) => void
}

async function restoreStartRole(context: StartRoleContext): Promise<void> {
  const { identity, vars, restoreRole, leftSession, sessionStderr } = context
  try {
    const outcome = await restoreRole(identity.id)
    if (outcome === "pending") vars.roleTransferFrom = identity.id
    else if (outcome === "settled") vars.roleTransferFrom = await leftSession()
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
    () => pruneStaleSessionNotices(options.stateDirectory),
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
  readonly vars: Pick<ChannelSessionState, "recordRouting" | "routing" | "sessionEnd">
  readonly event: ModEvent
}

function observeTurnEvent(context: TurnEventContext): void {
  const { vars, event } = context
  if (event.kind === "session-end") vars.sessionEnd = event.reason
  const routing = vars.recordRouting ?? vars.routing
  routing?.router.observe(event)
}

interface TurnRowContext extends TurnRoutingContext {
  readonly row: string
}

function turnMessageOf(context: TurnRowContext): string | undefined {
  return routedTurnState(context)?.messageOf(context.row)
}

interface NativeHostScope extends ChannelSetupPart, RelayPart, RecordRestorePart {
  readonly removalFollows: () => ChannelSessionLater["removalFollows"]
  readonly adoptRegisteredInterests: () => Promise<void>
  readonly requestHeartbeat: () => void
  readonly watchConnection: (connection: ChannelConnection) => void
  readonly awaitsRole: RoleRecordPart["awaitsRole"]
}

function nativeChannelHost(
  options: DispatchSessionOptions,
  native: NativeSessionOptions,
  scope: NativeHostScope,
): NativeChannelHost {
  const { vars, identity, sessionStderr, deliveryReply, userTopics, followedTopics } = scope
  const { closingRelays, ledger, refusedFollows, watchConnection } = scope
  const log = (line: string): void => sessionStderr(`envoy-channel: ${line}\n`)
  return {
    native,
    session: () => identity.id,
    clientInstanceID: options.clientInstanceID,
    directory: () => identity.directory,
    listener: options.client,
    clockOffset: () => options.clockOffset?.(),
    presence(sessionID, takes) {
      const label = machineLabel()
      return {
        protocol: ENVOY_PRESENCE_PROTOCOL,
        session_id: sessionID,
        client_instance_id: options.clientInstanceID,
        instance_missing: false,
        plugin: options.pluginName,
        plugin_version: options.pluginVersion,
        machine_id: machineID(),
        host: machineID(),
        ...(label === undefined ? {} : { machine_label: label }),
        dir: identity.directory,
        title: options.title?.(sessionID) ?? "",
        capabilities: takes,
      }
    },
    harness: (runtime, stopEnds) =>
      native.harness({
        runtime,
        notifier: options.notifier,
        turns: () => (vars.recorded === runtime ? vars.recordRouting?.router : undefined),
        stopEnds,
        reply: deliveryReply,
        dispatch: async (ms) => await options.dispatch?.(ms),
        listed(rendered, handled) {
          if (vars.recorded === runtime) {
            vars.recordDelivery?.listed(rendered, handled, runtime.now())
          }
        },
        warn: (refusal) => log(acceptRefused(refusal)),
        follows: scope.userFollows,
        askedFollows: scope.userAskedFollows,
        followedAfter: scope.topicTurns.isFollowedAfterClose,
        followAskedAt: scope.followAskedAt,
        restoreFollows: (topics) => scope.restoreCardFollows(runtime.binding.sessionId, topics),
        endFollows: (topics, closedAt, isPending) =>
          scope.endCardFollows(topics, closedAt, runtime.binding.sessionId, true, false, isPending),
      }),
    removals: () => ({
      ...scope.removalFollows(),
      dispatch: async (ms) => await options.dispatch?.(ms),
      followed: userTopics,
      async takeOut(topics, named, askedAt) {
        userTopics.blockRemovedPullRequestBases(named, topics, askedAt)
        scope.removalFollows().drop(topics)
      },
      log,
    }),
    recordOf: native.recordOf ?? scope.recordOf,
    left: async (sessionID) =>
      vars.resumed === sessionID ? [] : await readLeftSessions(options.stateDirectory, sessionID),
    async openRelay(runtime, link) {
      await vars.replayWriters.get(link.sessionId)?.idle()
      const view = await runtime.read()
      const replay = claudeRecordReplay(view)
      const check = (): void => {
        link.given.signal.throwIfAborted()
        if (vars.shuttingDown || vars.recorded !== runtime) {
          throw new Error("the session changed before its relay opened")
        }
      }
      check()
      const state = scope.followRecords(runtime, view, replay)
      vars.connection = link.connection
      vars.connectionLost = undefined
      ledger.restore(replay)
      vars.ledgerBound = link.sessionId
      await scope.adoptRegisteredInterests()
      check()
      scope.openRelay(
        { sessionID: link.sessionId, state, snapshot: consumerSnapshot(replay) },
        followedTopics.topics().filter((topic) => topic !== vars.directSubject),
        link,
      )
      watchConnection(link.connection)
      link.given.connection(true)
      native.useStream(link.connection)
    },
    async closeRelay(link) {
      if (vars.connection === link.connection) {
        scope.closeRelay(true)
        vars.removals?.end()
        vars.removals = undefined
        vars.connection = NO_CONNECTION
        vars.connectionLost = undefined
      }
      const closing = closingRelays.get(link.sessionId)?.closed
      if (closing !== undefined) await settledWithin(closing, STOP_ANSWERS_WAIT_MS)
      link.stop()
      await closeUnstartedConnection(link.connection)
    },
    began: scope.takeOverFollows,
    ended(topics) {
      refusedFollows.refuse(topics, NO_LONGER_LISTED)
      scope.endFollows(topics)
    },
    knownTopics: () => vars.stateWriter?.knownTopics?.() ?? [],
    asked: () => userTopics.asked(),
    asks: (names) => void userTopics.ask(names),
    pathMoved: scope.requestHeartbeat,
    awaitsRole: ({ project, role }) => scope.awaitsRole(roleClaimKey(project, role)),
    async tell(runtime, delivery, error) {
      const told = await runtime.answer(delivery, { error }, (client) =>
        deliveryReply(delivery, { error }, runtime.binding.sessionId, client),
      )
      if ("refused" in told) throw new Error(told.refused)
    },
    tellUntold: () => void vars.tellUntold?.(),
    log,
  }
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
  const recordRestorePart = installRecordRestore(
    options,
    { ...channelSetupPart, ...turnRestorePart },
    vars,
    later,
  )
  const deliveryOpeningPart = installDeliveryOpening(
    options,
    { ...channelSetupPart, ...relayPart, ...recordRestorePart },
    vars,
    later,
  )
  const roleRecordPart = installRoleRecord(options, { ...channelSetupPart, ...relayPart }, vars)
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
    topicTurns,
    sessionStderr,
    landing,
    routers,
    closeRecords,
    endRecords,
    delivery,
    turnStopLifetime,
    turnStop,
    handoffFile,
    sessionBefore,
    serialized,
    shutdownSettleMs,
    deregister,
    displayPendingGap,
    ledger,
    registeredInterests,
    adoptRegisteredInterests,
    openDelivery,
    restoreTurns,
    closingRelays,
    subscribeAgain,
    resubscribeRelay,
    closeRelay,
    renewRelayEpoch,
    followedTopics,
    refusedFollows,
    takeSavedFollows,
    dropFromTopicsAndRegistry,
    releaseAtListener,
    registry,
    registryOrNone,
    withoutPath,
    inboundOutage,
    registrations,
    rememberRole,
    moveRole,
    giveBackLeft,
    restoreRole,
    leftSession,
    reassertRole,
    transferRole,
    awaitsRole,
    adoptHandoff,
  } = {
    ...channelSetupPart,
    ...turnRestorePart,
    ...relayPart,
    ...deliveryOpeningPart,
    ...roleRecordPart,
    ...sessionAdoptionPart,
  }
  let reopening = false
  let shutdownStarted = false
  let endHeartbeats = (): void => undefined
  const endTraffic = (): void => {
    vars.recorded?.held?.end()
    vars.shuttingDown = true
    vars.removals?.end()
    endHeartbeats()
    registrations.stop()
    closeRelay()
  }
  later.replaced = (reason) => {
    if (vars.replaced) return
    vars.replaced = true
    sessionStderr(
      `envoy-channel: this session receives nothing more here: another process has it now (${reason})\n`,
    )
    endTraffic()
    void closeRecords()
    options.replaced?.()
  }
  later.unfollow = async (
    topics: readonly string[] | undefined,
    closedCard?: Parameters<ChannelSessionLater["unfollow"]>[1],
  ): Promise<UnsubscribeAnswer> => {
    const isPending = closedCard?.registryFirst === true ? undefined : closedCard?.isPending
    const isCloseWithdrawn = isPending !== undefined && (await isPending()) === false
    const requested =
      topics === undefined
        ? [...userTopics]
        : closedCard === undefined
          ? userTopics.endedBy(topics)
          : topics.filter(
              (topic) =>
                closedCard.issuedAt === undefined ||
                !topicTurns.isFollowedAfterClose(topic, closedCard.issuedAt),
            )
    const answered = {
      named: topics === undefined ? undefined : requested,
      inbox: vars.directSubject,
      role: vars.heldRole,
    }
    if (isCloseWithdrawn) return unsubscribeAnswer({ ...answered, removed: [] })
    if (closedCard?.registryFirst === true && requested.length > 0) {
      const sessionID = identity.id
      return await serialized(async () => {
        if ((await closedCard.isPending?.()) === false)
          return unsubscribeAnswer({ ...answered, removed: [] })
        if (vars.shuttingDown || vars.replaced || identity.id !== sessionID)
          throw new LoggableError("the session left before ending its follows")
        const stillWanted = (topic: string) =>
          closedCard.issuedAt !== undefined &&
          topicTurns.isFollowedAfterClose(topic, closedCard.issuedAt)
        const leaving = requested.filter((topic) => !stillWanted(topic))
        if (leaving.length > 0)
          await options.client.unsubscribe({
            sessionID,
            topics: leaving,
            exactTopics: true,
            shortRegistryKeys: vars.shortRegistryKeys,
            clientInstanceID: options.clientInstanceID,
          })
        const ended = leaving.filter((topic) => !stillWanted(topic))
        const removed = ended.filter((topic) => userTopics.delete(topic))
        await dropFromTopicsAndRegistry(removed, [])
        const saved = await ledger.followedChanged(ended)
        if (saved) await ledger.released(ended)
        return unsubscribeAnswer({
          ...answered,
          removed,
          warnings: saved ? [] : [FOLLOW_NOT_SAVED],
        })
      })
    }
    const removed = requested.filter((topic) => userTopics.delete(topic))
    const registryOnly = namedShortRegistryRemovals(
      topics === undefined ? undefined : requested,
      removed,
      vars.shortRegistryKeys,
    )
    if (removed.length === 0 && registryOnly === undefined && closedCard === undefined) {
      return unsubscribeAnswer({ ...answered, removed })
    }
    const unregistered = (closedCard === undefined ? removed : requested).filter(
      (topic) => !topic.startsWith(ROLE_TOPIC_PREFIX),
    )
    const exactShortKeys = registryOnly === undefined ? [] : [...registryOnly.values()]
    vars.native?.changed(unregistered, "unfollow")
    const saved = Promise.withResolvers<void>()
    const unsubscribing = dropFromTopicsAndRegistry(
      removed,
      unregistered,
      exactShortKeys,
      closedCard === undefined ? undefined : saved.promise,
    ).then(() => undefined, messageFor)
    const isSaved = await ledger
      .followedChanged(unregistered, exactShortKeys)
      .finally(saved.resolve)
    const error = await unsubscribing
    return unsubscribeAnswer({
      ...answered,
      removed:
        registryOnly === undefined || error !== undefined
          ? removed
          : [...removed, ...registryOnly.keys()],
      warnings: isSaved ? [] : [FOLLOW_NOT_SAVED],
      error,
    })
  }

  let areInterestsAdopted = options.hostRecords !== undefined
  const syncRegisteredInterests = async (): Promise<void> => {
    if (!areInterestsAdopted) {
      await adoptRegisteredInterests()
      areInterestsAdopted = true
      return
    }
    const registered = await registeredInterests()
    if (registered === undefined) return
    const { drifted, isListRead, state, exactShortKeys, shortReleases } = registered
    const released = releasedOnResume(shortReleases, state, userTopics)
    const gone = [...(isListRead ? drifted : []), ...released]
    topicTurns.remove(
      gone.filter((topic) => !topicForms(topic).some((form) => userTopics.has(form))),
    )
    await releaseAtListener(gone, exactShortKeys, state.unreleasedShortKeys)
  }

  let heartbeatInFlight = false
  let heartbeatRequested = false
  let outageReported = false
  const lacksRelay = (): boolean =>
    vars.native !== undefined && vars.relay?.sessionID !== identity.id
  const heartbeat = async (fromRetry = false): Promise<void> => {
    if (vars.shuttingDown) return
    reopenConnection()
    channelSetupPart.retryLegacyCloses()
    void vars.tellUntold?.()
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
        await transferRole()
        if (handedOffFrom !== undefined) {
          sessionStderr(
            `envoy: session id changed ${handedOffFrom} -> ${identity.id}; re-registered\n`,
          )
        }
        if (vars.shuttingDown) return
        await reassertRole(vars.registrationFailed)
        if (vars.shuttingDown) return
        await giveBackLeft()
        if (!lacksRelay()) await syncRegisteredInterests()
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
  if (options.native !== undefined) {
    vars.native = createNativeChannel(
      nativeChannelHost(options, options.native, {
        ...channelSetupPart,
        ...relayPart,
        ...recordRestorePart,
        removalFollows: () => later.removalFollows,
        adoptRegisteredInterests,
        requestHeartbeat,
        watchConnection,
        awaitsRole,
      }),
    )
  }

  followedTopics.follow(vars.directSubject)
  await restoreTurns()
  vars.cameFrom = handoffFile === undefined ? undefined : await sessionBefore(identity.id)
  vars.startOpening = openDelivery()
  await vars.startOpening.catch(() => undefined)
  if (!areInterestsAdopted) {
    await syncRegisteredInterests().catch((error: unknown) => {
      sessionStderr(
        `envoy-channel: could not read the registered interests (${messageFor(error)}); the next heartbeat retries\n`,
      )
    })
  }
  const closedBeforeFlush =
    vars.native === undefined
      ? await flushThroughRedials(vars.connection, options.startSignal)
      : undefined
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
  await serialized(async () => {
    await restoreStartRole({ identity, vars, restoreRole, leftSession, sessionStderr })
    await giveBackLeft()
  })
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
  if (!vars.shuttingDown) {
    const heartbeatTimer = setInterval(() => {
      void heartbeat()
    }, options.heartbeatMs)
    const unwatchHandoffFile = watchHandoffFile({ handoffFile, requestHeartbeat })
    endHeartbeats = () => {
      clearInterval(heartbeatTimer)
      unwatchHandoffFile()
    }
  }
  function connectionClosed(closed: ChannelConnection, closeError: unknown): void {
    if (vars.shuttingDown || closed !== vars.connection || lostConnections.has(closed)) return
    lostConnections.add(closed)
    vars.native?.relayIsUp(closed, false)
    vars.connectionLost = { closeError, dialError: undefined }
    if (vars.relay !== undefined) vars.relay.subscription = undefined
    sessionStderr(
      `envoy-channel: the NATS connection closed for good (${lostConnectionReason(vars.connectionLost)}); ${currentReopen() === undefined ? "nothing dials a new one" : "dialing a new one"}\n`,
    )
    registrations.register().catch(() => {
      vars.registrationFailed = true
    })
    reopenConnection()
  }

  function currentReopen(): ReopenConnection | undefined {
    return options.reopen ?? vars.native?.relay()?.reopen
  }

  function reopenConnection(): void {
    const lost = vars.connectionLost
    const reopen = currentReopen()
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
    if (vars.shuttingDown || vars.connectionLost !== lost) {
      void live.close().catch(() => undefined)
      return
    }
    vars.connection = live
    vars.native?.relayReopened(live)
    vars.followSession = reopened.followSession
    reopened.reportOutagesTo?.(inboundOutage)
    if (vars.relay !== undefined) subscribeAgain(vars.relay)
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
      vars.removals?.connected()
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
          if (status.type === "disconnect") vars.native?.relayIsUp(watched, false)
          if (status.type !== "reconnect") continue
          vars.native?.relayIsUp(watched, true)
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
  if (vars.native === undefined) watchConnection(vars.connection)

  options.startSignal?.removeEventListener("abort", closeRecords)

  const refuseWhileStopping = (tool: FollowTool): void => {
    const refusal = followRefusal(tool, {
      stopping: vars.shuttingDown,
      topicsUnread: vars.areTopicsUnread,
    })
    if (refusal !== undefined) throw new Error(refusal)
  }

  const channel: ChannelSession = {
    delivery,
    ...(turnStop === undefined ? {} : { turnStop }),
    topics: () => followedTopics.topics(),
    role() {
      if (vars.roleTransferFrom !== undefined) return "not known"
      return vars.heldRole === undefined ? "none" : "held"
    },
    follow: (topics) =>
      refusedFollows.during(async (refused) => {
        refuseWhileStopping("envoy_subscribe")
        const sessionID = identity.id
        const reading = takeSavedFollows()
        const askedAt = Date.now()
        const { requested, followedBefore, fresh } = userTopics.follow(
          topics,
          vars.directSubject,
          askedAt,
        )
        const asked = topicTurns.wait(requested, askedAt)
        topicTurns.follow(requested, askedAt, asked.turn)
        asked.end()
        for (const topic of fresh) followedTopics.follow(topic)
        const isChanged = userTopics.ask(topics, 0, askedAt) || fresh.length > 0
        if (vars.relay?.sessionID === sessionID) vars.relay.delivery.resumeFollows(fresh)
        else if (vars.unopened?.sessionID === sessionID) {
          for (const topic of fresh) vars.unopened.snapshot.follows[topic] ??= askedAt
          savePosition(vars.unopened, sessionStderr)
        }
        vars.native?.changed(requested, "follow")
        const waiting = vars.native?.waiting()
        const isSavedAgain = fresh.length === requested.length || (await reading) === undefined
        if (fresh.length < requested.length && isSavedAgain) {
          waiting?.savedIn(vars.stateWriter?.knownTopics?.() ?? [])
        }
        let isSaved = !isChanged || (await ledger.followedChanged())
        if (vars.relay?.sessionID === sessionID) {
          const kept = fresh.filter((topic) => userTopics.has(topic) && !asked.isOvertaken(topic))
          vars.relay.delivery.adoptFollows(kept, askedAt)
        }
        const sameSession = (): void => {
          if (identity.id !== sessionID) {
            throw new Error("the session changed before the listener registered the follow")
          }
        }
        let warnings: readonly string[] = []
        let error: string | undefined
        try {
          if (!vars.connection.isClosed()) await vars.connection.flush()
          sameSession()
          const answer = await registrations.register()
          sameSession()
          if (answer !== undefined) warnings = warningsForNamedTopics(answer, topics)
          else if (vars.shuttingDown) throw new RegistrationStoppingError()
          else if (registry() === undefined) throw withoutPath()
          else if (vars.native?.stands() !== true) throw new RegistrationStoppingError()
        } catch (failure) {
          error = messageFor(failure)
        }
        const stays = identity.id === sessionID
        if (isChanged && stays) isSaved = (await ledger.followedChanged()) || isSaved
        return subscribeAnswer({
          requested: stays ? requested : [],
          followedBefore,
          refused,
          warnings: isSaved && isSavedAgain ? warnings : [...warnings, FOLLOW_NOT_SAVED],
          error,
        })
      }),
    async unfollow(topics) {
      refuseWhileStopping("envoy_unsubscribe")
      return await later.unfollow(topics)
    },
    onRoleRegained(hook) {
      rememberRegainHook({ vars, hook })
    },
    capabilitiesChanged() {
      if (vars.shuttingDown) return
      vars.native?.deliveryModesChanged()
      registrations.register().catch((error: unknown) => {
        if (vars.shuttingDown) return
        sessionStderr(
          `envoy-channel: could not advertise this session's delivery modes (${messageFor(error)}); ${registrations.retryingText("the next heartbeat retries")}\n`,
        )
      })
    },
    observe(event) {
      observeTurnEvent({ vars, event })
      if (event.kind === "turn-start") displayPendingGap()
    },
    messageOf(row) {
      return turnMessageOf({ vars, row })
    },
    async rememberRole(role, isWanted, holderEpoch) {
      await serialized(() => rememberRole(role, isWanted, holderEpoch))
    },
    async whileClaiming(role, claim, sessionID = identity.id) {
      const refuseMove = (): void => refuseLegionRoleMove(channel, role)
      return await moveRole({ role, sessionID, refuseMove }, claim)
    },
    async ensureRegistered() {
      if (!registrations.acceptedAfter(0)) await registrations.register()
    },
    stopping() {
      return vars.shuttingDown
    },
    registry: registryOrNone,
    async shutdown(retainRegistration) {
      if (shutdownStarted) return
      shutdownStarted = true
      turnStopLifetime?.abort()
      void ledger.leave()
      const writers = Array.from(vars.replayWriters)
      endTraffic()
      const answersBy = Date.now() + STOP_ANSWERS_WAIT_MS
      const settleBy = Date.now() + shutdownSettleMs
      const savedBy = Date.now() + (options.savesAtStopMs ?? shutdownSettleMs)
      const closing = Array.from(closingRelays.values(), ({ closed }) => closed)
      const { native } = vars
      const waysClosed =
        native === undefined ? undefined : settledWithin(native.close(), shutdownSettleMs)
      const saveFollows = () =>
        vars.recorded === undefined ? undefined : native?.saveFollows(vars.recorded)
      const endAll = () =>
        endRecords(
          { closing, saves: [...writers.map(([, writer]) => writer.idle()), saveFollows()] },
          { settleBy, savedBy, answersBy },
        )
      const recordsEnded =
        options.hostRecords === undefined
          ? undefined
          : waysClosed === undefined
            ? endAll()
            : waysClosed.then(endAll)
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
      await settledWithin(Promise.all(closing), Math.max(0, settleBy - Date.now()))
      await followedTopics.close()
      const failure = await deregistered
      if (failure !== undefined) {
        process.stderr.write(
          `envoy-channel: session deregistration failed — ${messageFor(failure.error)}\n`,
        )
      }
      await recordsEnded
      await settledWithin(
        Promise.all(Array.from(routers, (router) => router.answersPosted?.())),
        Math.max(0, answersBy - Date.now()),
      )
      await Promise.all(writers.map(([, writer]) => writer.idle()))
      for (const [sessionID, writer] of writers) {
        if (writer.areFollowsSaved()) continue
        process.stderr.write(
          `envoy-channel: the last change of the topics that session ${sessionID} follows was not saved before the stop, so its next start follows the topics saved before that change\n`,
        )
      }
      for (const idle of dispatchIdles({ routers, landing })) await idle
    },
  }
  return channel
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
  const registry = (): SessionRegistry => runtime.session.registry?.() ?? runtime.client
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
      const { named, refusals } = refusingEmptyTopics(args.topics)
      const answer = await runtime.session.follow(named)
      return { ...answer, warnings: [...refusals, ...answer.warnings] }
    }
    case EnvoyToolOperation.unsubscribe: {
      const args = parseArguments(spec, input)
      return runtime.session.unfollow(args.topics)
    }
    case EnvoyToolOperation.listInterests: {
      parseArguments(spec, input)
      const interest = await registry().getInterest(identity.id)
      const interests = mergeInterestSources(interest.topics, runtime.session.topics())
      return {
        ...interest,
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
      const role = listenerRoleName(parseArguments(spec, input).role)
      refuseClaimWhileStopping(runtime.session, role)
      refuseLegionRoleMove(runtime.session, role)
      const sessionID = identity.id
      return await runtime.session.whileClaiming(role, async (released) => {
        const result = await registry().setRole({
          sessionID,
          role,
          clientInstanceID: runtime.clientInstanceID,
        })
        refuseClaimWhileStopping(runtime.session, role)
        if (!result.claimed) throw new Error(`role ${role} is held by ${result.holder}`)
        logRoleClaimWarnings(warnOnStderr, role, sessionID, result.warnings)
        await runtime.session.rememberRole(role, undefined, result.holderEpoch)
        return {
          ...(result.interest ?? (await registry().getInterest(sessionID))),
          ...(released === undefined ? {} : { released }),
          ...(result.warnings.length === 0 ? {} : { warnings: result.warnings }),
        }
      })
    }
    case EnvoyToolOperation.getRole: {
      const args = parseArguments(spec, input)
      const roles = registry()
      const note = roles.claimUnderWay?.(args.role)
      if (note !== undefined) return { role: args.role, note }
      const role = await roles.getRole(args.role)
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

export async function runEnvoyChannelServer(nativePath?: NativeBuild): Promise<void> {
  const parentPid = process.ppid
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
    relayAlone: relayAlone({
      tell(text) {
        starting = text
        const content = envoyNoticeText({ notice: text })
        const show = () => notifier.notification({ content, session: identity.id })
        untilShown(show, () => stopping).catch((error: unknown) => {
          serverStderr(`envoy-channel: the session was not told — ${messageFor(error)}\n`)
        })
      },
      async wasNative() {
        const binding = { sessionId: identity.id, journalId: identity.id }
        const read = await createClaudeHostRecords({ binding, configDir }).read(binding)
        return read.kind === "found" && wasNative(read.value)
      },
      waits: true,
    }),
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
  const serverClock = new ServerClock(() => Date.now())
  const client = createEnvoyClient({
    baseUrl: envoy.url,
    fetch: serverClock.observing(globalThis.fetch),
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
  const activeClaim = () => {
    const active = claim?.capability()
    return active?.sessionID === identity.id ? active : undefined
  }
  const publishWait =
    daemon === undefined
      ? undefined
      : taskReportWaitPublisher(
          activeClaim,
          process.env["LEGION_PROJECT"],
          async () => client.publish,
          (input, signal) => daemon.owed(input, { signal }),
        )
  const claimDispatch = async (sessionID: string): Promise<DispatchClient | undefined> => {
    if (sessionID !== identity.id || stopping) return undefined
    return userTurnDispatchClient(
      { id: sessionID, directory: identity.directory },
      configFile,
      DISPATCH_IN_PROCESS_DEADLINE_MS,
    )
  }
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
  const agentTold =
    inbox === undefined
      ? {}
      : {
          tellAgent: async (content: string) => {
            await inbox.notification({ content })
          },
        }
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
        claim: activeClaim,
        env: process.env,
        handoffReport: paneHandoffReport(process.env),
        branchHead: (step) => findPushedBranchHead({ env: process.env, step }),
        dispatch: claimDispatch,
        publishWait,
        ...agentTold,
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
    sessionId: () => identity.id,
    ...(paneInput === undefined ? {} : { pane: paneInput }),
    link: {
      request: (call, args, requestOptions) => {
        const link = modLink
        if (link === undefined) {
          return Promise.reject(
            new ModRequestNotSentError("this session has no link to Claude Code"),
          )
        }
        return link.request(call, args, requestOptions)
      },
      connected: () => modLink?.connected() === true,
    },
    warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
  })
  const booting = new AbortController()
  const configDir = configuredValue(process.env["CLAUDE_CONFIG_DIR"]) ?? join(homedir(), ".claude")
  const environment = {
    ENVOY_SESSION_ID: overrideSessionId,
    CLAUDE_CODE_SESSION_ID: process.env["CLAUDE_CODE_SESSION_ID"],
  }
  const offered =
    inbox === undefined
      ? undefined
      : await withTimeout(inbox.capabilities(), BRIDGE_OFFER_MS, "the Legion bridge's offer").catch(
          () => undefined,
        )
  if (offered !== undefined && !canConfirm(offered)) {
    serverStderr(
      "envoy-channel: the Legion bridge is older than this plugin and confirms no message\n",
    )
  }
  const claudeStartedAt = processStartedAt(process.ppid, Date.now())
  const hostRecords = sessionHostRecords({
    served: identity.id,
    transcript: claudeRuntimeId,
    configDir,
    requiresKeeper:
      pane?.launcherSaves === true ||
      configuredValue(process.env[CLAUDE_SAVE_SOCKET]) !== undefined,
    bridge: inbox,
    offered,
  })
  const notifier =
    hostRecords === undefined
      ? claudeSessionNotifier({
          claude,
          configDir,
          environment,
          pane: paneCards,
          sessionId: () => identity.id,
          signal: booting.signal,
        })
      : claudeNotifier(claude, undefined, undefined, paneCards)
  const servedSources = claudeTranscriptSources(configDir)
  const transcriptSources = (session: string, runtimeSession?: string): TranscriptSources =>
    servedSources(
      runtimeSession ??
        (configuredValue(overrideSessionId) === undefined
          ? session
          : (modLink?.sessionId() ?? claudeRuntimeId)),
      session,
    )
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
    void commandScope.stopAll().finally(() => {
      void modLink?.close().catch(() => undefined)
    })
    phaseHook?.stop()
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
    handoffFile: sessionHandoffFile(stateDirectory, process.ppid),
    warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
    attribute: (row) => claude.attributeRow(row),
  }).then((link) => {
    modLink = link
    link.onGivenUp(() => claude.modGivenUp())
    if (stopping) void link.close().catch(() => undefined)
    else void link.bound.then(() => linked.resolve(link))
  })

  const commandWaitingMs = shorterInterval(
    process.env,
    COMMAND_WAITING_VARIABLE,
    COMMAND_WAITING_MS,
    (text) => serverStderr(`envoy-channel: ${text}\n`),
  )

  const commandScope = createCommandScope()

  const shellAdapter = (): ShellHostAdapter =>
    createClaudeShellHostAdapter(
      currentSessionId,
      () => stopping,
      directory,
      parentPid,
      (text) => claude.showStatus(text),
    )

  const router = (
    state: UserTurnState,
    reply: UserTurnRouterOptions["reply"],
    taken: UserTurnRouterOptions["taken"],
    tell: TellSession,
    records?: ClaudeRecordRuntime,
  ): ClaudeUserTurnRouter => {
    const adapter = shellAdapter()
    return createChannelRouter(commandScope, adapter, {
      commandWaitingMs,
      dispatch: (ms) => userTurnDispatchClient(identity, configFile, ms),
      effortPicked: (effort) => agentStream?.pickedEffort(effort),
      holdsRow: (sessionId, rows) =>
        claudeConversationHolds(configDir, transcriptSessionId(sessionId, environment), rows),
      rowOnDisk: (sessionId, rows) =>
        claudeRowOnDisk(configDir, transcriptSessionId(sessionId, environment), rows),
      refreshSettings: () => agentStream?.refresh(),
      reply,
      session: claude,
      sessionId: () => identity.id,
      state,
      taken,
      tell,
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
    })
  }

  let connection: ChannelConnection | undefined
  const useStream = (next: ChannelConnection): void => {
    connection = next
    agentStream?.useConnection(next)
  }
  const nativeOptions = (
    path: NativeBuild,
    servers: PathServers,
    name: string,
  ): NativeSessionOptions => ({
    ...path,
    servers,
    ...nativeDial({
      name,
      listenerUrl: envoy.url,
      signal: booting.signal,
      stopping: () => stopping,
      warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
      useStream,
    }),
    harness: claudeMailHarness(claude),
    deliveryModes: () =>
      modLink?.connected() === true
        ? { kind: "known", takes: capabilities() }
        : { kind: "pending" },
  })
  const replaced = new AbortController()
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
      const servers = nativeWayServers(inbound)
      const native =
        nativePath !== undefined &&
        hostRecords !== undefined &&
        pane === undefined &&
        inboxSocket === undefined &&
        servers !== undefined
          ? nativeOptions(nativePath, servers, natsName)
          : undefined
      const dialled: ChannelInbound | undefined =
        native !== undefined
          ? { connection: NO_CONNECTION, stop: () => undefined, liveView: true }
          : await dialChannelInbound(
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
        useConnection: useStream,
      })
      const started = await startChannelSession(
        {
          identity,
          connection,
          notifier,
          ...(hostRecords === undefined
            ? {}
            : { hostRecords: { ...hostRecords, claudeStartedAt } }),
          askedFile: configuredValue(process.env[ASKED_FILE_VAR]),
          clockOffset: () => serverClock.offset(),
          claudeStop: {
            inboxSocket,
            stopSocket,
            ...(inbox === undefined ? {} : { inbox }),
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
          namesPath: true,
          dispatch: (ms) => userTurnDispatchClient(identity, configFile, ms),
          stateDirectory,
          clientInstanceID,
          title,
          pluginVersion: installedPluginVersion(bundlePath) ?? "source",
          pluginName: packageName,
          transcriptSources,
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
          replaced: () => replaced.abort(),
          ...(native === undefined ? { reopen } : { native }),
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
          startedAt: claudeStartedAt,
          ...(live.turnStop === undefined ? {} : { turnStop: live.turnStop }),
          transcript: {
            configDir,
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
          transcriptSources,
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
        signal: AbortSignal.any([booting.signal, replaced.signal]),
        log: logLegionLine,
        stop: endPane,
        onFirstTurn: (started) => {
          reportFirstTurn = started
        },
        replayTaskReports: (sessionID, signal) => {
          if (sessionID === identity.id) {
            void replayPendingTaskReports({
              session: sessionID,
              dispatch: () => claimDispatch(sessionID),
              signal,
              publishWait,
              ...agentTold,
              warn: logLegionLine,
            })
          }
        },
      })
      void claim.booted.then(claimBooted.resolve)
    }
    if (stopping) await session.shutdown()
    await stopped.promise
  } finally {
    await commandScope.stopAll()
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

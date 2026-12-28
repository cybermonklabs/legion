import { type Stats, unwatchFile, watchFile } from "node:fs"
import { type FileHandle, open, rm, stat } from "node:fs/promises"
import { homedir } from "node:os"
import { join } from "node:path"
import { setTimeout as delay, setImmediate as nextTurn } from "node:timers/promises"
import {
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
import { LoggableError, messageFor, natsFailureReason } from "@legion/envoy-client/errors"
import {
  inboundRestoredNoticeText,
  inboundUnavailableNoticeText,
  UNREACHED_RETRY_TEXT,
} from "@legion/envoy-client/inbound-outage"
import {
  createLauncherClient,
  type ConversationState,
  type ConversationWatcher,
  type LauncherClient,
  type LauncherDeliveryOutcome,
  LAUNCHER_SOCKET_VARIABLE,
  type LauncherRefusal,
  TurnDelivery,
} from "@legion/envoy-client/launcher-client"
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
  startHostAbiServer,
  HOST_ABI_POINTER_FILENAME,
  HostAbiDeliveryError,
  type HostAbiServer,
} from "@legion/host-abi"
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
  isTargetedPost,
  MOVED_BTW_REFUSAL,
  MOVED_COMMAND_REFUSAL,
} from "@legion/pi-shared/dispatch-user-turn"
import { bypassesSubscriber, parseDisposition } from "@legion/pi-shared/person-turn-event"
import { findPushedBranchHead, paneHandoffReport } from "@legion/pi-shared/handoff-record"
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { connect } from "nats"
import { z } from "zod"
import {
  MOD_PLUGIN_NAME,
  type ModContentBlock,
  type ModEvent,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "../hooks/mod-protocol"
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
}
import { CARD_HEAD, pluginWords } from "./agent-stream-claude"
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
import {
  type ClaudeSessionEnvironment,
  claudeProjectDirectory,
  claudeSessionId,
  configuredValue,
  findClaudeTranscript,
  pluginDataDirectory,
  transcriptSessionId,
} from "./claude-session"
import { bridgeSupportsStop, type ClaudeStopHost, createClaudeStop } from "./claude-stop"
import { claudeTimelineRow } from "./claude-transcript-events"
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
  type ClaudeUserTurnRouterOptions,
  COMMAND_WAITING_MS,
  COMMAND_WAITING_VARIABLE,
  createUserTurnRouter,
  type PreparedUserTurn,
  pendingWrites,
  replyWarning,
  type TellSession,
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
  readonly messageId?: string
  readonly dispatchMessageId?: string
  readonly take?: Take
  readonly blocks?: readonly Block[]
  /** True for a notice that asks nothing of the model, which starts no turn in an idle session. */
  readonly status?: true
  readonly carried?: string
}

export type ChannelNotification = ChannelNotificationOf<TakenMessage, ModContentBlock>

export type DeliveryReceiptAnswer =
  | { readonly as: "row"; readonly uuid: string }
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
    notification: async ({ content, blocks, eventId, dispatchMessageId, status }) => {
      if (status === true) {
        await claude.showStatus(content)
        return "taken"
      }
      let verified = false
      let skipHint: DurableScanPosition | undefined
      if (eventId !== undefined && findDurable !== undefined) {
        const scan = await findDurable(eventId)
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
        ...(verified ? { serverVerifiedAbsent: true as const } : {}),
      })
      if (receipt === undefined) return "taken"
      return { taken: "taken", receipt: receipt(answer, content, skipHint) }
    },
  }
}

const RECEIPT_POLL_MS = 50
const RECEIPT_TIMEOUT_MS = 5 * 60 * 1000

function fieldContainsText(field: unknown, text: string): boolean {
  if (typeof field === "string") return field.includes(text)
  if (!Array.isArray(field)) return false
  for (const block of field) {
    if (typeof block !== "object" || block === null) continue
    if ("text" in block && typeof block.text === "string" && block.text.includes(text)) return true
    if ("content" in block && typeof block.content === "string" && block.content.includes(text))
      return true
  }
  return false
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
    return timeline.uuid === answer.uuid && pluginDeliveryContainsText(data, content)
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

function pluginDeliveryContainsText(data: Record<string, unknown>, text: string): boolean {
  const words = pluginRowWords(data)
  if (words?.startsWith(text) || (words?.startsWith(CARD_HEAD) && words.includes(text))) return true
  const attachment = data["attachment"]
  if (typeof attachment === "object" && attachment !== null && "content" in attachment) {
    if (fieldContainsText(attachment.content, text)) return true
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
              if (timeline !== undefined && pluginDeliveryContainsText(data, needle)) {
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

function notifierPerSession(
  sessionId: () => string,
  notifierOf: (sessionId: string) => ChannelNotifier,
): ChannelNotifier {
  let served = { sessionId: sessionId(), notifier: notifierOf(sessionId()) }
  return {
    ...served.notifier,
    notification(message, relayDeliveryKey) {
      const current = sessionId()
      if (served.sessionId !== current) {
        served = { sessionId: current, notifier: notifierOf(current) }
      }
      return served.notifier.notification(message, relayDeliveryKey)
    },
  }
}

export function claudeNotifier(
  claude: Pick<ModSession, "connected" | "show" | "showStatus">,
  receipt?: DeliveryReceipt,
  findDurable?: FindDurableEvent,
  pane?: ChannelNotifier,
): ChannelNotifier {
  return {
    ...(pane ?? terminalNotifier(claude, receipt, findDurable)),
    note: (content) => (claude.connected() ? claude.showStatus(content) : undefined),
  }
}

/** Shows a session its messages, and confirms each from the transcript that Claude Code writes. */
export function claudeSessionNotifier(options: {
  readonly claude: Pick<ModSession, "connected" | "show" | "showStatus">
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

export type ChannelNotificationOutcome = "taken" | ChannelWithdrawal | TakenWithReceipt

interface ChannelNotifierOf<Notification> {
  notification(
    notification: Notification,
    relayDeliveryKey?: string,
  ): Promise<ChannelNotificationOutcome> | Promise<void>
  card?(notification: Notification): Promise<ChannelNotificationOutcome | undefined>
  note?(content: string): Promise<void> | undefined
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
  | { readonly receipt: Promise<void> }
type PreparedChannelHandoffOf<Handoff> =
  | { readonly handoff: Handoff }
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
  target: DispatchDelivery,
  result: DeliveryReplyArgs,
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

interface ChannelWaitingMark {
  ids?(): Promise<readonly string[]>
  finish(stopped: readonly string[] | undefined): readonly string[]
}

export interface ChannelDeliveryPath extends ChannelDelivery {
  markWaitingPersonMessages(): ChannelWaitingMark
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
  topics(): readonly string[]
  follow(topics: readonly string[]): Promise<FollowResult>
  unfollow(topics: readonly string[] | undefined): Promise<UnfollowResult>
  rememberRole(role: string): Promise<void>
  stopping(): boolean
  onRoleRegained(hook: RoleRegainHook): void
  capabilitiesChanged(): void
  observe(event: Event): void
  messageOf(row: string): string | undefined
  shutdown(retainRegistration?: () => Promise<boolean>): Promise<void>
  setLauncherDeliver?(
    fn: ((frame: ConsumerFrame, claim: DeliveryClaim) => Promise<"done" | "nak" | "fallthrough">) | undefined,
  ): void
}

export type ChannelSession = ChannelSessionOf<ModEvent>

interface ChannelSessionOptionsOf<Notification, Router, Title> {
  readonly identity: SessionIdentity
  readonly connection: ChannelConnection
  readonly notifier: ChannelNotifierOf<Notification>
  readonly capabilities: () => readonly DeliveryCapability[]
  readonly router?: Router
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
    return {
      content,
      ...(rendered.envelope?.event_id === undefined ? {} : { eventId: rendered.envelope.event_id }),
      ...dispatchCardFields({ input, rendered }),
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

function installPersonQueue() {
  const waiting = new Set<WaitingPersonDelivery>()
  const reservations = new Set<WaitingPersonDelivery>()
  const stopHolds = new Set<Promise<void>>()
  const stopsInFlight = new Set<Promise<void>>()
  const namedByStops = new Set<string>()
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
    return await refuse(
      delivery,
      recipient,
      "bridge's withdrawal",
      `Claude Code did not run this message: the Legion bridge withdrew it (${reason}). Send it again to run it.`,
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
  "waiting" | "reservations" | "releaseSlot" | "whileQueued" | "turns"
> &
  Pick<
    PersonRepliesPart,
    "refuseFull" | "admitTerminal" | "movedReply" | "settleReturnedCommand"
  > & {
    readonly input: Pick<ChannelDeliveryInput, "routing" | "bridgeQueue" | "unreadPersonMessages">
    readonly rendered: RenderInboundResult
    readonly lifetime: ChannelDeliveryLifetime
    readonly recipient: string
    readonly frame: ConsumerFrame | undefined
    readonly checkRecipient: () => void
  }

type StartedPersonDelivery =
  | { readonly refused: Promise<"refused"> }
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
    let reserved = 0
    for (const other of reservations) {
      if (other.recipient === recipient && other.lifetime.isOpen()) reserved += 1
    }
    if (reserved >= WITHDRAWABLE_MESSAGE_LIMIT) {
      lifetime.started()
      return { refused: refuseFull(candidate, recipient) }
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
      : turns.preparing.then<PreparedChannelHandoff | undefined>(async () => {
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
  "waiting" | "stopHolds" | "stopsInFlight" | "namedByStops" | "releaseSlot"
> & {
  readonly input: Pick<ChannelDeliveryInput, "identity" | "unreadPersonMessages">
}

function markWaitingMessages(context: WaitingMarkContext): ChannelWaitingMark {
  const { input, waiting, stopHolds, stopsInFlight, namedByStops, releaseSlot } = context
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
}

export function createChannelDelivery(input: ChannelDeliveryInput): ChannelDeliveryPath {
  const deliveryQueuePart = installDeliveryQueue(input)
  const { vars } = deliveryQueuePart
  const personQueuePart = installPersonQueue()
  const personRepliesPart = installPersonReplies(input, personQueuePart)
  const { inbox, queued, list, notification, passOverLateBtw, bridgeWithdrew } = {
    ...deliveryQueuePart,
    ...personRepliesPart,
  }
  return {
    enqueue({ subject, raw, late, frame, deliveryKey }, lifetime) {
      const recipient = input.identity.id
      const rendered = renderInbound(raw, recipient, subject)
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
      if ("refused" in person) return person.refused
      const { entry, prepared, startHandoff, guardWrite } = person
      const run = queued<ChannelDeliveryResult>(async () => {
        const turn = prepared === undefined ? undefined : await prepared
        const refusal = entry?.admission === undefined ? undefined : await entry.admission
        const step = personTurnStep({ entry, write: turn, refusal })
        if ("early" in step) return step.early
        const { write } = step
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
                const card = notification(shown, shown.content)
                return shown.envelope !== undefined && input.notifier.card !== undefined
                  ? input.notifier.card(card)
                  : input.notifier.notification(card, deliveryKey)
              })
            : await write.handoff()
        if (typeof outcome === "object" && "settlement" in outcome) {
          return {
            settlement: outcome.settlement.then((end) => {
              if (end === "withdrawn") return end
              list(rendered)
              return true
            }),
          }
        }
        if (typeof outcome === "object" && "outcome" in outcome) {
          const withdrawn = withdrawnPersonMessage({ rendered, write, outcome })
          return await bridgeWithdrew(withdrawn, recipient, outcome.reason)
        }
        if (outcome === "withdrawn" || outcome === "refused") return outcome
        const pending =
          typeof outcome === "object" && "receipt" in outcome ? outcome.receipt : undefined
        const takenOutcome = outcome === "taken" || pending !== undefined ? "taken" : outcome
        checkSession()
        recordShownTake({ input, rendered, recipient, write, outcome: takenOutcome })
        list(rendered)
        if (pending !== undefined) return { receipt: pending }
        return true
      })
      return reservedDeliveryResult({ ...personQueuePart, entry, run })
    },
    markWaitingPersonMessages() {
      return markWaitingMessages({ ...personQueuePart, input })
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
    restoreDelivery,
  }
}

type ChannelSetupPart = ReturnType<typeof installChannelSetup>

type TurnRestoreScope = Pick<PersonTurnSetup, "routers" | "taken"> & {
  readonly identity: Pick<SessionIdentity, "id">
  readonly reply: UserTurnRouterOptions["reply"]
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

  // Launcher-first delivery: when set, the relay tries the launcher before the
  // person turn routing. This is set by the host-abi integration when
  // ENVOY_LAUNCHER_SOCKET is configured (agent session). The launcher handles
  // the actual turn start, proof tracking and busy/stop detection.
  let launcherFirstDeliver:
    | ((frame: ConsumerFrame, claim: DeliveryClaim) => Promise<"done" | "nak" | "fallthrough">)
    | undefined

  const setLauncherDeliver = (
    fn: ((frame: ConsumerFrame, claim: DeliveryClaim) => Promise<"done" | "nak" | "fallthrough">) | undefined,
  ): void => {
    launcherFirstDeliver = fn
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

    // Launcher-first path: when a launcher is wired, try it before the
    // person turn routing. The launcher owns the turn lifecycle.
    if (launcherFirstDeliver !== undefined) {
      const result = await launcherFirstDeliver(frame, claim)
      if (result === "done") {
        claim.settle()
        frame.done()
        if (identityOf !== undefined) await ledger.recordDeliveredFor(owner.sessionID, identityOf)
        owner.delivery.persist()
        return
      }
      if (result === "nak") {
        claim.release()
        frame.nak("other")
        return
      }
      // "fallthrough" — no launcher available or launcher refused, use normal path
    }

    const handoff: RelayHandoff = { frame, claim, handed: false, replyOnClose: undefined }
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
      if (typeof result === "object" && "receipt" in result) {
        receiptPromise = result.receipt
        outcome = true
      } else {
        outcome = typeof result === "object" ? await result.settlement : result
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
    sessionID: string,
    state: ReplayStateWriter,
    restored: ConsumerDeliverySnapshot | undefined,
  ): void => {
    closeRelay()
    const consumer: ConsumerDelivery = createConsumerDelivery({
      sessionID,
      ledger,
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
    setLauncherDeliver,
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
    },
    setLauncherDeliver(
      fn: ((frame: ConsumerFrame, claim: DeliveryClaim) => Promise<"done" | "nak" | "fallthrough">) | undefined,
    ): void {
      relayPart.setLauncherDeliver(fn)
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
  const booting = new AbortController()
  const receiptConfigDir =
    configuredValue(process.env["CLAUDE_CONFIG_DIR"]) ?? join(homedir(), ".claude")
  const notifier = claudeSessionNotifier({
    claude,
    configDir: receiptConfigDir,
    environment: {
      ENVOY_SESSION_ID: overrideSessionId,
      CLAUDE_CODE_SESSION_ID: process.env["CLAUDE_CODE_SESSION_ID"],
    },
    pane: paneCards,
    sessionId: () => identity.id,
    signal: booting.signal,
  })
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
      tell,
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
  let hostAbiServer: HostAbiServer | undefined
  let launcherClient: LauncherClient | undefined
  let conversationWatcher: ConversationWatcher | undefined
  let unwatchHostAbiTurns: (() => void) | undefined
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
            configDir: receiptConfigDir,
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

    // -----------------------------------------------------------------------
    // Host-abi server: expose turn/stop/conversation to sibling plugins.
    // The host-abi handlers let sibling plugins (e.g. claude-code-dispatch)
    // query and control turn state through the local Unix socket.
    // -----------------------------------------------------------------------
    if (session !== undefined && !stopping) {
      const live = session

      // Track turn state from the channel's turnStop (person sessions).
      let hostAbiTurnState:
        | { readonly running: false; readonly lastEnded?: { readonly turn: string; readonly reason: string } }
        | { readonly running: true; readonly turn: string }
        = { running: false }

      if (live.turnStop?.watchTurns !== undefined) {
        unwatchHostAbiTurns = live.turnStop.watchTurns((state) => {
          if (state === undefined) return
          hostAbiTurnState = state
        })
      }

      // Start host-abi server and write pointer file.
      // No socketDir — let the server create a fresh temp directory via
      // mkdtemp() so a stale socket from a crashed previous run cannot
      // cause EADDRINUSE. The pointer file tells clients where to find it.
      hostAbiServer = await startHostAbiServer({
        hostPid: process.ppid,
        pointerFile: join(stateDirectory, HOST_ABI_POINTER_FILENAME),
      })
      // register() returns the actual numeric generation from the
      // host-abi server. Use it for every person-turn event delivered
      // to the subscriber.
      let gateGeneration = hostAbiServer.register({
        session: identity.id,
        major: 1,
        capabilities: ["turn", "stop", "conversation"],
      })

      // Create launcher client when ENVOY_LAUNCHER_SOCKET is set (agent session).
      // Guard against an unresolved ${...} template from the MCP env block.
      const rawSocket = process.env[LAUNCHER_SOCKET_VARIABLE]
      const launcherSocketPath = rawSocket?.startsWith("${") ? undefined : configuredValue(rawSocket)
      if (launcherSocketPath !== undefined) {
        launcherClient = createLauncherClient({
          socketPath: launcherSocketPath,
          signal: booting.signal,
          onError: (err) => serverStderr(`envoy-channel: launcher client error: ${err.message}\n`),
          onDisconnected: () => serverStderr("envoy-channel: launcher socket disconnected\n"),
        })

        // Active TurnDelivery instances for messages in flight. The conversation
        // watcher calls resume() only on deliveries for the ended conversation.
        // Key is the NATS relay reply subject.
        const activeTurnDeliveries = new Map<string, { delivery: TurnDelivery; conversation: string; mode: string }>()

        // Deliveries awaiting a conversation change (other-conversation refusal).
        // When the conversation watcher reports a new conversation, these get
        // cancelled and replaced with new TurnDelivery instances for the new
        // conversation. This avoids falling through to the person turn routing.
        const otherConvPending = new Map<string, {
          messageId: string
          blocks: readonly { type: "text"; text: string }[]
          resolve: (v: "done" | "nak" | "fallthrough") => void
          old: TurnDelivery
        }>()

        // Tracks the latest conversation from the watcher, so new deliveries
        // created after other-conversation use the current one.
        let watcherConversation = identity.id

        // The conversation watcher tracks the launcher's view of the turn
        // state. On every turn end (any reason including stopped), it calls
        // resume() on each active TurnDelivery that is busy-waiting or stopped.
        // The launcher server decides whether to start a turn or answer stopped.
        // No end without read proof is ever treated as "done" by the plugin.
        conversationWatcher = launcherClient.watchConversation((state: ConversationState) => {
          if (state.state === "not-open") {
            hostAbiTurnState = { running: false }
            return
          }
          // Track the conversation for other-conversation reevaluation.
          const newConv = state.conversation ?? watcherConversation
          const convChanged = newConv !== watcherConversation
          watcherConversation = newConv

          if (state.turn !== undefined) {
            hostAbiTurnState = { running: true, turn: state.turn }
          } else {
            hostAbiTurnState = {
              running: false,
              ...(state.ended !== undefined
                ? { lastEnded: { turn: state.ended.turn, reason: state.ended.reason } }
                : {}),
            }
            // v12 contract: after EVERY end without read proof (including stopped),
            // ask the launcher again. resume() works from both busy-waiting and
            // stopped states. The launcher answers stopped if it had answered busy
            // for the message before the stop, otherwise it starts a turn.
            if (state.ended !== undefined) {
              for (const entry of activeTurnDeliveries.values()) {
                if (entry.conversation === newConv) entry.delivery.resume()
              }
            }
          }

          // v12 contract: when the conversation changes (other-conversation was
          // answered), reevaluate pending deliveries with the launcher using the
          // new conversation. Cancel old TurnDelivery, create new one.
          if (convChanged && otherConvPending.size > 0) {
            for (const [key, pending] of otherConvPending) {
              otherConvPending.delete(key)
              pending.old.cancel()
              activeTurnDeliveries.delete(key)
              // Create a new TurnDelivery with the new conversation
              const d = new TurnDelivery({
                socket: launcherClient!.socket,
                conversation: newConv,
                messageId: pending.messageId,
                blocks: pending.blocks,
                onConfirmed: () => {
                  activeTurnDeliveries.delete(key)
                  otherConvPending.delete(key)
                  pending.resolve("done")
                },
                onBusy: () => {},
                onRefused: (code: LauncherRefusal) => {
                  if (code === "stopped") return
                  activeTurnDeliveries.delete(key)
                  otherConvPending.delete(key)
                  pending.resolve("nak")
                },
                onError: (err: Error) => {
                  activeTurnDeliveries.delete(key)
                  otherConvPending.delete(key)
                  serverStderr(`envoy-channel: launcher delivery error (re-eval): ${err.message}\n`)
                  pending.resolve("nak")
                },
                signal: booting.signal,
              })
              activeTurnDeliveries.set(key, { delivery: d, conversation: newConv, mode: "aside" })
              void d.request()
            }
          }
        })

        // Wire the launcher into the inbound relay delivery path.
        // Only message frames go to the launcher. Non-message frames (shell
        // commands, Stop, side questions, context injections) fall through
        // to the person turn routing — they are not turn requests.
        //
        // When a Dispatch subscriber is connected via host-abi, the event is
        // delivered to Dispatch first. The subscriber's decision gates the
        // single TurnDelivery executor — no independent turn request is made.
        // When no subscriber is connected, TurnDelivery runs directly
        // (standalone behavior).
        live.setLauncherDeliver?.(async (frame, _claim) => {
          const identityOf = deliveryIdentity(frame.data)
          if (identityOf === undefined) return "fallthrough"

          // Extract the message content. Only actual Dispatch message deliveries
          // go to the launcher. Shell commands, context injections and other
          // non-message frames skip the launcher entirely.
          const rendered = renderInbound(frame.data, identity.id, frame.subject)
          if (rendered.skip || rendered.delivery === undefined) return "fallthrough"

          // Non-person card guard: frames without an authoritative
          // envelope source or Dispatch actor are not person turns.
          // Do NOT send these to the subscriber — fall through to
          // TurnDelivery directly (standalone behavior).
          if (rendered.envelope?.source === undefined || rendered.dispatchActor === undefined) {
            return "fallthrough"
          }

          const messageId = rendered.delivery.id

          // Commands and btw bypass the subscriber. Commands route
          // through prepare() → acceptUserTurn → runTyped. btw routes
          // through prepare() → runBtw. The shared bypassesSubscriber
          // function is the single source of truth for this check.
          if (bypassesSubscriber(rendered.delivery)) {
            return "fallthrough"
          }

          // Claim first-handling proof once on the envoy side.
          // This cannot cross a process boundary (it's a closure on
          // the NATS consumer frame). The proof is sent with the event
          // so the subscriber can pass it to Dispatch in the HTTP call.
          const firstHandling = frame.claimFirstHandling?.()
          // Dispatch gate: deliver the person-turn event to the subscriber
          // and consume the typed disposition.
          //
          // The subscriber returns a PersonTurnDisposition in the result
          // field of the HostAbiDisposition:
          //   accepted: run TurnDelivery with the accepted body
          //   refused: nak so NATS redelivers
          //   withdrawn: drop the event (do NOT retry)
          //
          // Error categories from host-abi deliver():
          //   STANDALONE     — explicit standalone registration
          //                    (deliveryMode: "standalone"). Bypass the
          //                    dispatch gate, fall through to TurnDelivery.
          //   NO_SUBSCRIBER  — subscriber unavailable. Nak so NATS
          //                    redelivers when the subscriber connects.
          //   SUBSCRIBER_DISCONNECTED — was connected, now dropped. Nak.
          //   DUPLICATE_DELIVERY — event already in flight. Nak.
          //   other — unexpected handler failure. Nak.
          let acceptedBody: string | undefined
          let acceptedMode: string | undefined
          let acceptedConversation: string | undefined
          {
            try {
              const decision = await hostAbiServer!.deliver(identity.id, messageId, {
                type: "person-turn",
                content: rendered.content,
                session: identity.id,
                generation: gateGeneration,
                conversation: watcherConversation,
                delivery: rendered.delivery,
                envelopeSource: rendered.envelope?.source,
                actor: rendered.dispatchActor,
                storedAt: frame.storedAt,
                ...(firstHandling !== undefined
                  ? { firstHandling: { key: firstHandling.key, token: firstHandling.token } }
                  : {}),
              })
              // Validate the disposition through the shared parser.
              const disp = parseDisposition(decision.result)
              if (disp === undefined) {
                // The subscriber returned an invalid or missing disposition.
                serverStderr(
                  `envoy-channel: subscriber returned unparseable disposition for ${messageId}\n`,
                )
                return "nak"
              }
              // Require the messageId on every disposition kind, including withdrawn.
              if (disp.messageId !== messageId) {
                serverStderr(
                  `envoy-channel: disposition messageId mismatch for ${messageId}\n`,
                )
                return "nak"
              }
              if (disp.kind === "accepted") {
                // The outer acceptance flag must agree with the disposition kind.
                if (!decision.accepted) {
                  serverStderr(
                    `envoy-channel: disposition is accepted but outer flag is false for ${messageId}\n`,
                  )
                  return "nak"
                }
                // Require body, mode, and conversation on accepted dispositions.
                if (typeof disp.body !== "string" || disp.body === "") {
                  serverStderr(
                    `envoy-channel: accepted disposition for ${messageId} has no body\n`,
                  )
                  return "nak"
                }
                if (disp.mode === undefined) {
                  serverStderr(
                    `envoy-channel: accepted disposition for ${messageId} has no mode\n`,
                  )
                  return "nak"
                }
                if (disp.conversation === undefined) {
                  serverStderr(
                    `envoy-channel: accepted disposition for ${messageId} has no conversation\n`,
                  )
                  return "nak"
                }
                acceptedBody = disp.body
                acceptedMode = disp.mode
                acceptedConversation = disp.conversation
              } else if (disp.kind === "withdrawn") {
                // Withdrawn: the outer flag must be false (not accepted).
                if (decision.accepted) {
                  serverStderr(
                    `envoy-channel: disposition is withdrawn but outer flag is true for ${messageId}\n`,
                  )
                  return "nak"
                }
                return "done"
              } else {
                // Refused: the outer flag must be false.
                if (decision.accepted) {
                  serverStderr(
                    `envoy-channel: disposition is refused but outer flag is true for ${messageId}\n`,
                  )
                  return "nak"
                }
                return "nak"
              }
            } catch (err) {
              if (err instanceof HostAbiDeliveryError && err.code === "STANDALONE") {
                // Explicit standalone registration (deliveryMode: "standalone").
                acceptedBody = rendered.content
                acceptedMode = rendered.delivery.mode
                acceptedConversation = watcherConversation
              } else {
                // NO_SUBSCRIBER, SUBSCRIBER_DISCONNECTED, DUPLICATE_DELIVERY,
                // or unexpected error. Nak so NATS redelivers.
                return "nak"
              }
            }
          }

          // ---- Mode routing ----
          // Commands and btw bypass the subscriber (early return above).
          // Only aside/steer turns reach this point. The accepted mode,
          // body and conversation from the disposition are authoritative.
          const resolvedMode = acceptedMode ?? rendered.delivery.mode
          const resolvedConversation = acceptedConversation ?? watcherConversation
          const resolvedBody = acceptedBody ?? rendered.content

          // Plain turn: TurnDelivery sends the accepted body to the launcher.
          const { promise, resolve } = Promise.withResolvers<"done" | "nak" | "fallthrough">()
          const replyKey = frame.reply ?? messageId
          const acceptedBlocks: readonly { type: "text"; text: string }[] = [
            { type: "text" as const, text: resolvedBody },
          ]
          const delivery = new TurnDelivery({
            socket: launcherClient!.socket,
            conversation: resolvedConversation,
            messageId,
            blocks: acceptedBlocks,
            onConfirmed: () => {
              activeTurnDeliveries.delete(replyKey)
              resolve("done")
            },
            onBusy: () => {
              // Stay in busy-waiting. The conversation watcher calls resume()
              // when the turn ends. Do not resolve yet — the TurnDelivery
              // will be retried by resume() and the next answer resolves.
            },
            onRefused: (code: LauncherRefusal) => {
              if (code === "stopped") {
                // v12: only a returned stopped refusal defers until a genuine
                // next turn. The delivery stays in activeTurnDeliveries so the
                // conversation watcher calls resume() on the next turn end.
                return
              }
              activeTurnDeliveries.delete(replyKey)
              if (code === "closing") {
                resolve("nak")
                return
              }
              if (code === "other-conversation") {
                otherConvPending.set(replyKey, {
                  messageId,
                  blocks: acceptedBlocks,
                  resolve,
                  old: delivery,
                })
                return
              }
              // not-open: nak so NATS redelivers when the session opens.
              resolve("nak")
            },
            onError: (err: Error) => {
              activeTurnDeliveries.delete(replyKey)
              serverStderr(`envoy-channel: launcher delivery error: ${err.message}\n`)
              resolve("nak")
            },
            signal: booting.signal,
          })
          activeTurnDeliveries.set(replyKey, { delivery, conversation: resolvedConversation, mode: resolvedMode })
          void delivery.request()
          return promise
        })
      }

      // ---- host-abi method: turn (sibling plugin query) ----
      // Sibling plugins ask this to deliver a message through the launcher.
      // When no launcher is available, this reports the state only.
      hostAbiServer.onMethod("turn", async (_session, params) => {
        const p = params as {
          conversation?: string
          message?: string
          blocks?: readonly { type: string; text?: string }[]
          existing?: { turn?: string; row?: string }
        } | undefined
        if (p?.message === undefined || p.blocks === undefined) {
          return { state: "refused", code: "not-open" }
        }

        // Launcher-first: delegate to the shared launcher client
        if (launcherClient !== undefined) {
          const outcome: LauncherDeliveryOutcome = await launcherClient.deliver(
            p.conversation ?? identity.id,
            p.message,
            p.blocks as readonly { type: string; text?: string }[],
            p.existing,
          )
          if (outcome.outcome === "confirmed") {
            return { state: "started", turn: outcome.turn, proof: outcome.proof }
          }
          if (outcome.outcome === "busy") {
            return { state: "busy", turn: outcome.turn }
          }
          if (outcome.outcome === "stopped") {
            return { state: "refused", code: "stopped" }
          }
          if (outcome.outcome === "refused") {
            return { state: "refused", code: outcome.code }
          }
          if (outcome.outcome === "closing") {
            return { state: "refused", code: "closing" }
          }
        }

        // No launcher: report current state. No delivery — the caller must
        // use the NATS relay for actual message delivery.
        if (hostAbiTurnState.running) {
          return { state: "busy", turn: hostAbiTurnState.turn }
        }
        return { state: "refused", code: "not-open" }
      })

      // ---- host-abi method: stop ----
      // v9 contract: stopped, nothing, not-known
      hostAbiServer.onMethod("stop", async (_session, params) => {
        const p = params as { conversation?: string; turn?: string } | undefined
        if (p?.turn === undefined) {
          return { state: "nothing" }
        }

        // Launcher-first stop
        if (launcherClient !== undefined) {
          const result = await launcherClient.stop(
            p.conversation ?? identity.id,
            p.turn,
          )
          return { state: result.state }
        }

        // Person session fallback: use channel turnStop
        if (live.turnStop === undefined) {
          return { state: "nothing" }
        }
        if (!hostAbiTurnState.running || hostAbiTurnState.turn !== p.turn) {
          return { state: "nothing" }
        }
        const result = await live.turnStop.stopTurn(p.turn)
        return { state: result.outcome === "stopped" ? "stopped" : "nothing" }
      })

      // ---- host-abi method: conversation ----
      // v9 contract: state, conversation, cwd, turn?, ended?
      hostAbiServer.onMethod("conversation", async () => {
        const result: Record<string, unknown> = {
          state: "open",
          conversation: identity.id,
          cwd: directory,
        }
        if (hostAbiTurnState.running) {
          result.turn = hostAbiTurnState.turn
        } else if ("lastEnded" in hostAbiTurnState && hostAbiTurnState.lastEnded !== undefined) {
          result.ended = hostAbiTurnState.lastEnded
        }
        return result
      })

      // ---- host-abi method: turn-state ----
      // Dispatch subscriber delegates handled/handle to the envoy's
      // UserTurnState via this method. The subscriber does not duplicate
      // the state file. dispatch-session will own this after the split.
      hostAbiServer.onMethod("turn-state", async (_session, params) => {
        const p = params as { action?: string; key?: string } | undefined
        const state = vars.routing?.state
        if (state === undefined || typeof p?.key !== "string") {
          return { error: "no state or missing key" }
        }
        if (p.action === "handled") {
          return { handled: state.handled(p.key) }
        }
        if (p.action === "handle") {
          await state.handle(p.key)
          return { ok: true }
        }
        return { error: `unknown action: ${p.action}` }
      })

      // ---- host-abi method: ping ----
      hostAbiServer.onMethod("ping", async () => "pong")
    }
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
    conversationWatcher?.stop()
    launcherClient?.destroy()
    unwatchHostAbiTurns?.()
    await hostAbiServer?.stop().catch(() => undefined)
  }
}

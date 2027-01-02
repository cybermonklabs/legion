import { existsSync, type Stats, unwatchFile, watchFile } from "node:fs"
import { rm } from "node:fs/promises"
import { homedir } from "node:os"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import {
  AGENT_STREAM_LIMITS,
  DELIVERY_CAPABILITIES,
  type DeliveryCapability,
  type LegacyAgentSubject,
  legacyAgentSubject,
  normalizeSubscriptionTopic,
  ROLE_TOPIC_PREFIX,
  roleClaimKey,
  SESSION_LIVE_WINDOW_MS,
  type TranscriptSources,
  topicForms,
  zodSchemaApi,
} from "@legion/contracts"
import { ENVOY_PRESENCE_PROTOCOL } from "@legion/contracts/envoy-native"
import { forgetBrokerSession } from "@legion/envoy-client/broker-credential"
import {
  type DeliveryReplyArgs,
  type DispatchDelivery,
  postDeliveryReply,
} from "@legion/envoy-client/delivery"
import { activeDispatchSettings } from "@legion/envoy-client/dispatch-config"
import {
  DISPATCH_IN_PROCESS_DEADLINE_MS,
  DispatchClient,
  type DispatchClientOptions,
} from "@legion/envoy-client/dispatch-http"
import { sessionDirectory as dispatchSessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { LoggableError, messageFor } from "@legion/envoy-client/errors"
import {
  FOLLOW_NOT_SAVED,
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
import { heldMessagesOfSessions } from "@legion/envoy-client/host/held-messages"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { NativeBuild } from "@legion/envoy-client/host/native-build"
import { createStoreHold } from "@legion/envoy-client/host/record-delivery"
import type { Binding, HostRead, RecordView } from "@legion/envoy-client/host/records"
import {
  type RecordsOutage,
  recordsOutage,
  type StatusLine,
} from "@legion/envoy-client/host/records-outage"
import { createTopicTurns, type TakeFollows } from "@legion/envoy-client/host/removals"
import {
  ASKED_FILE_VAR,
  savedFollows,
  takeFollowsOfEnvoyAgent,
} from "@legion/envoy-client/host/saved-follows"
import type { InboxEntry } from "@legion/envoy-client/host/session-inbox"
import type { OpenRecord } from "@legion/envoy-client/host/session-mail-host"
import { unlistedWishes } from "@legion/envoy-client/host/session-mail-news"
import type { RoleClaimAnswer, SessionRegistry } from "@legion/envoy-client/host/session-registry"
import type { NativeRemovalHost } from "@legion/envoy-client/host/session-transport"
import { machineID, machineLabel } from "@legion/envoy-client/machine"
import type { NatsServers } from "@legion/envoy-client/nats-connection"
import { ServerClock } from "@legion/envoy-client/server-clock"
import {
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionSettings,
} from "@legion/envoy-client/session-settings"
import { settledWithin } from "@legion/envoy-client/settled-within"
import { postSlackReply } from "@legion/envoy-client/slack-post"
import {
  refusingEmptyTopics,
  registrationTopics,
  rememberedTopics,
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
  expandSubscriptionTopics,
  holderStateOf,
  listenerRoleKey,
  listenerRoleName,
  mayActOnRoleRecord,
  mergeInterestSources,
  newClientInstanceID,
  roleHeldBy,
  type SetRoleInput,
  UNNAMED_HOLDER,
  withoutCredentialOncePerSession,
} from "@legion/envoy-client/transport"
import { findPushedBranchHead, paneHandoffReport } from "@legion/pi-shared/handoff-record"
import {
  replayPendingTaskReports,
  taskReportWaitPublisher,
} from "@legion/pi-shared/legion-phase-ops"
import { RoleClaimStoppingError } from "@legion/pi-shared/role-claim-stopping"
import {
  CLAUDE_STOP_NOT_KNOWN,
  type UntoldWithdrawalsHost,
  untoldStops,
} from "@legion/pi-shared/stop-told"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { z } from "zod"
import type { ModContentBlock, ModEvent, ModSessionEndReason } from "../hooks/mod-protocol"
import { name as packageName, version as packageVersion } from "../package.json" with {
  type: "json",
}
import { type AgentStreamRunner, startAgentStream } from "./agent-stream-runner"
import type { CameBy } from "./came-by-move"
import type { ChannelConnection } from "./channel-topics"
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
  type ClaudeRecordDeliveryOptions,
  type ClaudeRecordRuntime,
  type ClaudeRecordRuntimeOptions,
  claudeRecordLifetime,
  claudeRecordTurnState,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
  type DeliveryRecords,
  DeliveryVisitEndedError,
  moveOwedCards,
  untilAborted,
} from "./claude-record-delivery"
import {
  claudeRecordFollows,
  claudeRecordFollowWriter,
  type RestoredFollows,
  type SessionFollowWriter,
  takeOverClaudeRecords,
} from "./claude-record-takeover"
import {
  claudeHostRecordsFile,
  claudeProjectDirectory,
  claudeSessionId,
  configuredValue,
  findClaudeTranscript,
  pluginDataDirectory,
  transcriptSessionId,
} from "./claude-session"
import { bridgeSupportsStop, type ClaudeStopHost, createClaudeStop } from "./claude-stop"
import { claudeTranscriptSources } from "./claude-transcript-sources"
import { processStartedAt } from "./codex/codex-process-reads"
import { commandStarters } from "./command-starters"
import { inboundOffChannelSession, serveEnvoyOff } from "./envoy-off"
import type { HostFileSteps } from "./host-file-records"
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
import { acceptRefused } from "./recorded-user-turns"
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
  pendingWrites,
  type TellSession,
  type UserTurnRouter,
  type UserTurnRouterOptions,
} from "./user-turn-router"
import {
  markCommandStarted,
  pruneStaleSessionTurns,
  type UserTurnState,
  userTurnStateFile,
} from "./user-turn-state"

const CHANNEL_INSTRUCTIONS =
  "Use Envoy tools to message sessions, subscribe to events or manage role claims. " +
  "For Dispatch work, including asks, run `dispatch` in Bash. Run `dispatch --help` to find a command. " +
  "Load the `using-dispatch` skill for the workflow."
const HANDOFF_POLL_MS = 250
const STOP_ANSWERS_WAIT_MS = 3_000
const HEARTBEAT_RETRY_MIN_MS = 20_000
const HEARTBEAT_RETRY_SPREAD_MS = 20_000
const CLEARED_CARDS_MS = 5_000
const ROLE_CLAIM_WAIT_MS = SESSION_LIVE_WINDOW_MS + 10_000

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

interface ChannelNotificationOf<Block> {
  readonly content: string
  readonly eventId?: string
  readonly messageId?: string
  readonly dispatchMessageId?: string
  readonly identity?: HandledIdentity
  readonly blocks?: readonly Block[]
  readonly status?: true
  readonly githubWithheld?: true
  readonly session?: string
  readonly line?: StatusLine
  readonly carried?: string
  readonly inputUuid?: string
  readonly repeats?: string
  readonly cameBy?: CameBy
  readonly cameFor?: string
  readonly mayWrite?: () => Promise<void>
}

export type ChannelNotification = ChannelNotificationOf<ModContentBlock>

export function terminalNotifier(
  claude: Pick<ModSession, "show" | "showStatus">,
): ChannelNotifier {
  return {
    notification: async ({
      content,
      blocks,
      eventId,
      dispatchMessageId,
      mayWrite,
      status,
      cameFor,
    }) => {
      if (status === true) {
        await claude.showStatus(content, eventId)
        return "taken"
      }
      const { end } = await claude.show({
        content: blocks ?? [{ type: "text", text: content }],
        text: content,
        ...(eventId === undefined ? {} : { eventId }),
        ...(dispatchMessageId === undefined ? {} : { dispatchMessageId }),
        ...(mayWrite === undefined ? {} : { mayWrite }),
        ...(cameFor === undefined ? {} : { sessionId: cameFor }),
      })
      return end === undefined ? "taken" : { settlement: end }
    },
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

export function claudeNotifier(
  claude: Pick<ModSession, "show" | "showStatus">,
): ChannelNotifier {
  return { ...terminalNotifier(claude), note: (content) => claude.showStatus(content) }
}

export interface ChannelWithdrawal {
  readonly outcome: "withdrawn"
  readonly reason: string
}

export interface WaitingMessage {
  readonly settlement: Promise<MessageEnd>
}

export type ChannelNotificationOutcome =
  | "taken"
  | WaitingMessage
  | ChannelWithdrawal
  | { readonly outcome: "not-known"; readonly reason: string }
  | { readonly outcome: "repeat-pending"; readonly reason: string; readonly inputUuid: string }

interface ChannelNotifierOf<Notification> {
  notification(
    notification: Notification,
  ): Promise<ChannelNotificationOutcome> | Promise<void>
  card?(notification: Notification): Promise<ChannelNotificationOutcome | undefined>
  note?(content: string): Promise<void> | undefined
}

export type ChannelNotifier = ChannelNotifierOf<ChannelNotification>

export type RoleRegainReason = "reclaimed" | "reregistered"
export type RoleRegainHook = (role: string, reason: RoleRegainReason) => Promise<void>

interface RecordedTurnRouting {
  readonly router: UserTurnRouter
  readonly state: UserTurnState
}

type ChannelReply = (
  target: DispatchDelivery,
  result: DeliveryReplyArgs,
  recipient: string,
  client?: DispatchClientOptions,
) => Promise<void>

export interface ChannelDelivery {
  inbox(): readonly InboxEntry[]
}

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
  status(content: string, context?: string | StatusLine): Promise<void>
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
  }) => Pick<ClaudeRecordDeliveryOptions, "bridgeQueue" | "unreadPersonMessages">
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
  rememberRole(role: string, isWanted?: () => boolean): Promise<void>
  whileClaiming<Answer>(
    role: string,
    claim: (released?: string) => Promise<Answer>,
    sessionID?: string,
  ): Promise<Answer>
  role(): "held" | "none" | "not known"
  stopping(): boolean
  registry(): SessionRegistry
  onRoleRegained(hook: RoleRegainHook): void
  capabilitiesChanged(): void
  observe(event: Event): void
  messageOf(row: string): string | undefined
  shutdown(): Promise<void>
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
}

interface ChannelSessionOptionsOf<Notification, Title> {
  readonly identity: SessionIdentity
  readonly notifier: ChannelNotifierOf<Notification>
  readonly client: Pick<EnvoyClient, "getRole" | "getInterest">
  readonly heartbeatMs: number
  readonly configFile: SessionConfigFile
  readonly dispatch?: (ms: number) => Promise<DispatchClient | undefined>
  readonly adopted?: (previous: string, next: string) => void
  readonly replaced?: () => void
  readonly native: NativeSessionOptions
  readonly startSignal?: AbortSignal
  readonly userAgent?: string
  readonly savesAtStopMs?: number
  readonly writePersistedRole?: typeof writePersistedRole
  readonly stateDirectory: string
  readonly clientInstanceID: string
  readonly handoffPid?: number
  readonly notesEveryMove?: boolean
  readonly title?: Title
  readonly stampTitle?: (sessionId: string, title: string) => void
  readonly pluginVersion: string
  readonly pluginName: string
}

type BuildRouter = (
  state: UserTurnState,
  reply: UserTurnRouterOptions["reply"],
  taken: UserTurnRouterOptions["taken"],
  tell: TellSession,
  records: ClaudeRecordRuntime,
) => UserTurnRouter

interface HostRecordsOptions {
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
  readonly router?: BuildRouter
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
    await postDeliveryReply(config, replySessionId, delivery, ordinaryReply, userAgent, client)
    return
  }
  await postDeliveryReply(config, replySessionId, delivery, result, userAgent, client)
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

export function sessionHostRecords(session: {
  readonly served: string
  readonly transcript: string
  readonly configDir: string
  readonly requiresKeeper: boolean
}): ClaudeRecordsConfig | undefined {
  const { configDir, requiresKeeper, served, transcript } = session
  return served === transcript ? { configDir, requiresKeeper } : undefined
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

interface AwaitedRole {
  readonly role: string
  readonly from: string
  readonly since: number
  readonly isTold: boolean
}

interface ChannelSessionStateOf<RecordRouting, Records, RecordDelivery> {
  directSubject: LegacyAgentSubject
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
  restored: string | undefined
  followWriter: SessionFollowWriter | undefined
  readonly followWriters: Map<string, SessionFollowWriter>
  isForkUnsaved: boolean
  saveRefused: PromiseWithResolvers<string>
  sessionLeft: PromiseWithResolvers<void>
  areTopicsUnread: boolean
  startOpening: Promise<void> | undefined
  roleTransferFrom: string | undefined
  roleAwaited: AwaitedRole | undefined
  cameFrom: string | undefined
  resumed: string | undefined
  regained: RoleRegainHook | undefined
  roleTransferFailureReported: boolean
  registrationFailed: boolean
}

type ChannelSessionState = ChannelSessionStateOf<
  RecordedTurnRouting,
  ClaudeRecordRuntime,
  ClaudeRecordDelivery
>

function newChannelSessionState(
  initial: Pick<ChannelSessionState, "directSubject" | "shuttingDown">,
): ChannelSessionState {
  return {
    directSubject: initial.directSubject,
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
    restored: undefined,
    followWriter: undefined,
    followWriters: new Map(),
    isForkUnsaved: false,
    saveRefused: Promise.withResolvers<string>(),
    sessionLeft: Promise.withResolvers<void>(),
    areTopicsUnread: false,
    startOpening: undefined,
    roleTransferFrom: undefined,
    roleAwaited: undefined,
    cameFrom: undefined,
    resumed: undefined,
    regained: undefined,
    roleTransferFailureReported: false,
    registrationFailed: false,
  }
}

interface ChannelSessionLater {
  native: NativeChannel
  register: () => Promise<void>
  openSession: () => Promise<void>
  replaced: (reason: string) => void
  removalFollows: Pick<
    NativeRemovalHost,
    "turns" | "isFollowed" | "isFollowedAfter" | "inTurn"
  > & {
    readonly drop: (topics: readonly string[]) => void
  }
}

interface DispatchRepliesContext {
  readonly identity: Pick<SessionIdentity, "id" | "directory">
  readonly options: Pick<DispatchSessionOptions, "userAgent" | "configFile">
}

function dispatchReply(context: DispatchRepliesContext): ChannelReply {
  const { identity, options } = context
  const userAgent = options.userAgent ?? CLAUDE_ENVOY_USER_AGENT
  return (target, result, recipient, client) =>
    postDispatchReply(
      { id: recipient, directory: identity.directory },
      options.configFile,
      target,
      result,
      userAgent,
      recipient,
      client,
    )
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
  const routers = new Set<Pick<UserTurnRouter, "idle">>()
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
): Pick<ClaudeRecordDeliveryOptions, "bridgeQueue" | "unreadPersonMessages"> {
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

interface SessionNoticesContext {
  readonly options: Pick<DispatchSessionOptions, "notifier">
  readonly identity: Pick<SessionIdentity, "id">
}

function sessionNotices(
  context: SessionNoticesContext,
): Pick<ChannelDeliveryPath, "notice" | "status"> {
  const { options, identity } = context
  const show = async (notification: ChannelNotification): Promise<void> => {
    const { notifier } = options
    if (notifier.card === undefined) await notifier.notification(notification)
    else await notifier.card(notification)
  }
  return {
    async notice(content, addressed, identified, session = identity.id) {
      if (addressed !== undefined && addressed !== identity.id) {
        throw new Error(
          `the notice names session ${addressed}, and this process serves ${identity.id}`,
        )
      }
      await show({
        content,
        ...(identified === undefined ? { session } : { identity: identified }),
      })
    },
    async status(content, context) {
      await show({
        content,
        status: true,
        session: identity.id,
        ...(typeof context === "object" ? { line: context } : {}),
        ...(typeof context === "string" ? { eventId: context } : {}),
      })
    },
  }
}

const NOTHING_WAITS: ChannelWaitingMark = { finish: () => [] }

interface RecordedDeliveryContext extends SessionNoticesContext {
  readonly vars: Pick<ChannelSessionState, "recordDelivery">
  readonly later: Pick<ChannelSessionLater, "native">
}

function recordedDeliveryPath(context: RecordedDeliveryContext): ChannelDeliveryPath {
  const { vars, later } = context
  const notices = sessionNotices(context)
  return {
    inbox: () => vars.recordDelivery?.inbox() ?? [],
    notice: (...notice) => (vars.recordDelivery ?? notices).notice(...notice),
    status: (...status) => (vars.recordDelivery ?? notices).status(...status),
    markWaitingPersonMessages: () =>
      later.native.markStop(
        () => vars.recordDelivery?.markWaitingPersonMessages() ?? NOTHING_WAITS,
      ),
  }
}

interface RecordedTurnStopContext {
  readonly vars: Pick<ChannelSessionState, "recordDelivery">
  readonly later: Pick<ChannelSessionLater, "native">
  readonly stopHost: ChannelTurnStop | undefined
}

function recordedTurnStop(context: RecordedTurnStopContext): ChannelTurnStop | undefined {
  const { vars, later, stopHost } = context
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
          const onNative = later.native.stopped(
            outcome,
            async (attempts) => (await records?.newestOf(attempts)) ?? [],
          )
          if (outcome.outcome !== "stopped") {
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
  const deliveryReply = dispatchReply({ identity, options })
  const userTopics = new FollowedTopics()
  const topicTurns = createTopicTurns()
  const vars = newChannelSessionState({
    directSubject,
    shuttingDown: options.startSignal?.aborted === true,
  })
  options.startSignal?.addEventListener(
    "abort",
    () => {
      void saveFollowed()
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
  const { bridgeQueue = false, unreadPersonMessages } =
    turnStopParts?.stopInput({ options, terminalMod }) ?? {}
  const delivery = recordedDeliveryPath({ options, identity, vars, later })
  const { turnStopLifetime, turnStop: stopHost } = turnStopParts?.start({
    options,
    identity,
    delivery,
    sessionStderr,
  }) ?? { turnStopLifetime: undefined, turnStop: undefined }
  const turnStop = recordedTurnStop({ vars, later, stopHost })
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
  const showStatus = (content: string, context?: string | StatusLine): Promise<void> =>
    vars.shuttingDown ? Promise.resolve() : delivery.status(content, context)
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

  const followedTopics = (): readonly string[] => [
    ...new Set<string>([vars.directSubject, ...userTopics]),
  ]

  const saveFollowed = async (): Promise<boolean> => {
    const { followWriter } = vars
    if (vars.shuttingDown || vars.restored !== identity.id || followWriter === undefined) {
      return false
    }
    if (later.native.stands()) return true
    const topics = rememberedTopics([...userTopics])
    const asked = userTopics.asked().filter((topic) => topics.includes(topic))
    const waiting = later.native.waiting()
    const saved = followWriter.save({ topics, asked }).then(() => waiting.savedIn(topics))
    try {
      await Promise.race([saved, vars.sessionLeft.promise])
      return true
    } catch (error) {
      sessionStderr(
        `envoy-channel: could not save the topics this session follows (${messageFor(error)}); the next change carries them\n`,
      )
      return false
    }
  }
  const refusalOf = (save: Promise<unknown>): Promise<string | undefined> =>
    Promise.race([save.then(() => undefined), vars.saveRefused.promise])

  return {
    vars,
    identity,
    deliveryReply,
    userTopics,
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
    followedTopics,
    saveFollowed,
    refusalOf,
  }
}

type ChannelSetupPart = ReturnType<typeof installChannelSetup>

type TurnRestoreScope = Pick<PersonTurnSetup, "routers" | "taken"> & {
  readonly deliveryReply: ChannelReply
  readonly tell: TellSession
}

function installTurnRestore(
  options: Pick<DispatchSessionOptions, "router">,
  scope: TurnRestoreScope,
  vars: ChannelSessionState,
) {
  const { deliveryReply, tell, routers, taken } = scope
  const restoreTurns = (): void => {
    vars.recordRouting = undefined
    const active = vars.recorded
    if (active === undefined || options.router === undefined) return
    const state = claudeRecordTurnState(active)
    const reply: UserTurnRouterOptions["reply"] = (target, result, _, client) =>
      deliveryReply(target, result, active.binding.sessionId, client)
    const router = options.router(state, reply, taken, tell, active)
    routers.add(router)
    vars.recordRouting = { router, state }
  }

  return { restoreTurns }
}

type TurnRestorePart = ReturnType<typeof installTurnRestore>

interface TurnRoutingContext {
  readonly vars: Pick<ChannelSessionState, "recordRouting">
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

function installFollows(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart,
  vars: ChannelSessionState,
  later: ChannelSessionLater,
) {
  const {
    identity,
    userTopics,
    topicTurns,
    sessionStderr,
    serialized,
    followedTopics,
    saveFollowed,
  } = scope
  const refusedFollows = new RefusedFollows()

  later.removalFollows = {
    turns: topicTurns,
    isFollowed: (topic) => userTopics.has(topic),
    isFollowedAfter: (topic, askedAt) =>
      topicForms(topic).some((form) => userTopics.has(form)) &&
      topicTurns.isFollowedAfter(topic, askedAt),
    inTurn: (_topics, ask) => serialized(ask),
    drop(topics) {
      for (const topic of topics) userTopics.delete(topic)
    },
  }

  const takeOverFollows = (topics: readonly string[], times: ReadonlyMap<string, number>): void => {
    for (const topic of topics) {
      userTopics.add(topic)
      const at = times.get(topic)
      if (at !== undefined) topicTurns.takeOver(topic, at)
    }
  }

  const endFollows = (topics: readonly string[]): void => {
    for (const topic of topics) userTopics.delete(topic)
    topicTurns.remove(noLongerFollowed(topics, (topic) => userTopics.has(topic)))
  }

  const takeSavedFollows = async (): Promise<string | undefined> => {
    const { followWriter } = vars
    if (later.native.stands() || followWriter === undefined) return undefined
    if (vars.recorded?.hold.waiting()) return "this session's records do not answer yet"
    const began = topicTurns.newest()
    const take: TakeFollows = ({ added, left: gone, leftAt, since, dated }) => {
      if (vars.followWriter !== followWriter || vars.restored !== identity.id) {
        return { topics: [] }
      }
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
      endFollows(gone.filter((topic) => !again.includes(topic)))
      takeOverFollows(added.topics ?? [], since)
      for (const topic of [...(added.topics ?? []), ...dated]) {
        if (userTopics.has(topic)) topicTurns.takeOver(topic, since.get(topic) ?? 0)
      }
      userTopics.ask(added.asked ?? [])
      void saveFollowed()
      return {
        topics: again,
        asked: userTopics.asked().filter((topic) => again.includes(topic)),
        askedAt: askTimes,
      }
    }
    return await Promise.race([
      followWriter.takeChanges(take).then(() => undefined, messageFor),
      vars.saveRefused.promise,
      vars.sessionLeft.promise.then(() => "this session was left"),
    ])
  }

  const registry = (): SessionRegistry | undefined => later.native.registry()
  const withoutPath = (): LoggableError => later.native.noPathYet()
  const registryOrNone = (): SessionRegistry =>
    registry() ?? noPathRegistry(options.client, withoutPath)

  const releaseTopics = async (topics: readonly string[]): Promise<void> => {
    topicTurns.remove(topics)
    if (topics.length === 0) return
    await serialized(async () => {
      if (vars.replaced) return
      const followed = new Set(followedTopics())
      const released = noLongerFollowed(expandSubscriptionTopics(topics), (topic) =>
        followed.has(topic),
      )
      if (released.length === 0) return
      await registry()?.unsubscribe({ sessionID: identity.id, topics: released })
    })
  }

  const stampSessionTitle = sessionTitleStamp({ options, identity, sessionStderr })

  const registerNow = async (): Promise<void> => {
    if (vars.shuttingDown) return
    const opening = vars.startOpening
    vars.startOpening = undefined
    if (!later.native.isOpen(identity.id)) {
      await (opening ?? later.openSession())
      if (vars.shuttingDown) return
    }
    await takeSavedFollows()
    if (vars.shuttingDown) return
    stampSessionTitle(sessionTitleOf({ options, identity }))
    await later.native.register(() =>
      registrationTopics(vars.directSubject, followedTopics(), heldRoles({ vars })),
    )
  }

  let registering: Promise<void> | undefined
  const register = (): Promise<void> => {
    registering ??= serialized(async () => {
      registering = undefined
      await registerNow()
    })
    return registering
  }
  later.register = register

  return {
    refusedFollows,
    takeSavedFollows,
    takeOverFollows,
    endFollows,
    releaseTopics,
    registry,
    registryOrNone,
    withoutPath,
    register,
  }
}

type FollowsPart = ReturnType<typeof installFollows>

function installRecordRestore(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart & TurnRestorePart,
  vars: ChannelSessionState,
  later: ChannelSessionLater,
) {
  const {
    identity,
    sessionStderr,
    showStatus,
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
    later.register().catch((error: unknown) => {
      if (vars.shuttingDown) return
      sessionStderr(
        `envoy-channel: could not open the way to Envoy of a fork whose follows are saved now (${messageFor(error)}); the next heartbeat retries\n`,
      )
    })
  }
  const recordsOf = (
    config: DispatchSessionOptions["hostRecords"],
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
  const heldMessagesOf = heldMessagesOfSessions()
  const restoreRecords = async (
    config: DispatchSessionOptions["hostRecords"],
    sessionId: string,
  ): Promise<RestoredFollows | undefined> => {
    const binding = { sessionId, journalId: sessionId }
    const left = vars.followWriters.get(sessionId)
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
      isCommand: (body) => body.startsWith("/"),
      tell: (target, notice) => deliveryReply(target, { error: notice }, sessionId),
      save: active.complete,
      failed: (messageId, error) =>
        sessionStderr(
          `envoy-channel: could not settle what the person of message ${messageId} heard of a Stop — ${messageFor(error)}\n`,
        ),
    }
    vars.tellUntold = untoldStops({
      ...untoldHost,
      view: active.read,
      now: active.now,
      wasUnnamed: (person) => later.native.wasUnnamed(person),
      notKnown: CLAUDE_STOP_NOT_KNOWN,
    })
    vars.recordDelivery = createClaudeRecordDelivery({
      identity,
      runtime: () => active,
      notifier: options.notifier,
      router: () => vars.recordRouting?.router,
      reply: deliveryReply,
      ...(options.dispatch === undefined ? {} : { dispatch: options.dispatch }),
      bridgeQueue,
      ...(unreadPersonMessages === undefined ? {} : { unreadPersonMessages }),
      stderr: sessionStderr,
      stopping: () => vars.shuttingDown || vars.recorded !== active,
      waits: outage.waits,
      runningTurns,
      endsOnNative: (identity) => later.native.untilEnded(identity),
      markStarted: (attemptKey) =>
        markCommandStarted(userTurnStateFile(options.stateDirectory, sessionId), attemptKey),
    })
    restoreTurns()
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
    const follows = { ...claudeRecordFollows(view), ...left?.state() }
    const writer = claudeRecordFollowWriter(active, follows.state, left?.idle())
    vars.followWriters.set(sessionId, writer)
    vars.followWriter = writer
    return follows
  }

  return { recordOf, restoreRecords }
}

type RecordRestorePart = ReturnType<typeof installRecordRestore>

function installSessionOpening(
  options: DispatchSessionOptions,
  scope: ChannelSetupPart & RecordRestorePart,
  vars: ChannelSessionState,
  later: ChannelSessionLater,
) {
  const { identity, userTopics, topicTurns, refusalOf, saveFollowed, restoreRecords } = scope

  const restoreFollows = async (): Promise<boolean> => {
    const sessionID = identity.id
    if (vars.restored === sessionID) return true
    const saved = await restoreRecords(options.hostRecords, sessionID)
    if (saved === undefined) return false
    vars.restored = sessionID
    for (const name of rememberedTopics(saved.state?.topics)) {
      const topic = normalizeSubscriptionTopic(name)
      if (userTopics.has(topic)) continue
      userTopics.add(topic)
      const since = saved.since?.[name] ?? 0
      topicTurns.follow([topic], since)
      const lastAskAt = saved.lastAskAt.get(topic)
      if (lastAskAt !== undefined)
        topicTurns.follow([topic], Math.max(since, Math.min(lastAskAt, Date.now())))
    }
    userTopics.ask(saved.state?.asked ?? [])
    return true
  }

  const takeUnlistedWishes = async (recorded: ClaudeRecordRuntime): Promise<void> => {
    const view = await recorded.read()
    const { asked, lastAskAt } = savedFollows(view)
    for (const topic of unlistedWishes(view).follow) {
      if (!userTopics.has(topic))
        topicTurns.follow([topic], Math.min(lastAskAt.get(topic) ?? 0, Date.now()))
      userTopics.add(topic)
    }
    userTopics.ask(asked)
  }

  const openSession = async (): Promise<void> => {
    await later.native.settled(identity.id)
    if (!(await restoreFollows())) return
    if (vars.isForkUnsaved) {
      const refusal = await refusalOf(saveFollowed())
      if (refusal !== undefined) throw new RecordsClosedError(refusal)
      vars.isForkUnsaved = false
    }
    const { recorded } = vars
    if (recorded === undefined) return
    await takeUnlistedWishes(recorded)
    await vars.recordDelivery?.showOwed()
    if (vars.shuttingDown) return
    later.native.open(recorded)
    void recorded.displaysConfirmed().catch(() => undefined)
  }
  later.openSession = openSession

  return { openSession }
}

interface RoleRequest {
  readonly role: string
  readonly sessionID: string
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
  scope: ChannelSetupPart & FollowsPart,
  vars: ChannelSessionState,
  later: Pick<ChannelSessionLater, "native">,
) {
  const { identity, serialized, sessionStderr, showNotice } = scope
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
    later.native.stands() && !awaitsRole(role)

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
    void later.native.namesLeft(identity.id).then(() => dropRoleRecord(note))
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
  const askForRole = (input: SetRoleInput): Promise<RoleClaimAnswer> => roles().setRole(input)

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
    vars.heldRole = isClaimed ? role : undefined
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
      const holding = await roles().getRole(role).catch(undefinedOnNotFound)
      if (holding?.holder !== leftUnder) return true
      if (vars.shuttingDown) return false
      const claim = await askForRole({ sessionID: leftUnder, role, soft: true })
      if (!claim.claimed) return claim.holder !== leftUnder
      logRoleClaimWarnings(warnOnStderr, role, leftUnder, claim.warnings)
    }
    if (isWanted) return true
    if (vars.shuttingDown) return false
    await roles().unsubscribe({ sessionID: identity.id, topics: [ROLE_TOPIC_PREFIX + role] })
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
        const isGiven = !stays && (await giveBack(each, isWanted).catch(leftNotGiven))
        if (!isGiven) owed.push(each)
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

  const checkMove = ({ role, sessionID }: RoleRequest): void => {
    if (vars.shuttingDown) throw new RoleClaimStoppingError(role)
    if (identity.id !== sessionID) {
      throw new Error(`the session changed before it got the role ${role}, so its own role stays`)
    }
  }

  let roleMoves: Promise<unknown> = Promise.resolve()
  let running: RoleMove | undefined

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
    const standing: RoleClaimAnswer = { claimed: false, holder }
    if (vars.shuttingDown || holder === sessionID || !heldBy) return standing
    if (heldBy !== clientInstanceID && heldBy !== record?.client_instance_id) return standing
    const moved = await ask(holder)
    if (vars.shuttingDown) return moved
    if (!moved.claimed && moved.holder === holder) await leaveClaimStanding(role, holder)
    return moved
  }

  const rememberRole = async (role: string, isWanted?: () => boolean): Promise<void> => {
    if (running === undefined) return await takeRole(role)
    running.isGranted = true
    checkMove(running)
    if (isWanted?.() === false) throw new Error(`nothing waits for the role ${role} any more`)
    await takeRole(role)
    if (vars.shuttingDown) throw new RoleClaimStoppingError(role)
  }

  const endFailedMove = async (move: RoleMove): Promise<void> => {
    const { file, role, sessionID, leaves, isGranted, isLeftStanding } = move
    requestedRole = undefined
    if (vars.shuttingDown) return
    const isSessionLeft = identity.id !== sessionID
    if (isGranted && !isLeftStanding && (isSessionLeft || !sameRole(role, vars.heldRole))) {
      const owed: LeftRole = {
        role,
        session_id: sessionID,
        left_by: options.clientInstanceID,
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
        const claimed = await claim(leaves?.role)
        requestedRole = undefined
        await dropRoleRecord(file)
        return claimed
      } catch (error) {
        await serialized(() => endFailedMove(move))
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
    const stands = later.native.stands()
    const isLeft = vars.cameFrom !== undefined && persisted.session_id !== sessionID
    if (isLeft) leftRole = persisted.role
    const claim = await claimHeldRole(persisted.role, persisted)
    if (vars.shuttingDown) return "pending"
    if (!claim.claimed) {
      const { holder } = claim
      if (holder === sessionID) return "pending"
      const isUnnamed = stands && holder === UNNAMED_HOLDER
      if (isLeft && (isUnnamed || holder === persisted.session_id)) {
        if (sameRole(persisted.role, vars.heldRole)) vars.heldRole = undefined
        const named = isUnnamed ? holder : previousSessionID
        return waitForRole(persisted.role, previousSessionID, named)
      }
      if (holder !== persisted.session_id) await loseRole(persisted.role, holder, previousFile)
      return "settled"
    }
    logRoleClaimWarnings(warnOnStderr, persisted.role, sessionID, claim.warnings)
    vars.heldRole = persisted.role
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
    if (vars.roleTransferFrom !== undefined) return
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
    if ("leaves" in hostRecords) {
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
  scope: ChannelSetupPart & TurnRestorePart,
  vars: ChannelSessionState,
  later: Pick<ChannelSessionLater, "native">,
) {
  const {
    identity,
    userTopics,
    retireRecords,
    handoffFile,
    sessionBefore,
    restoreTurns,
    saveFollowed,
    topicTurns,
  } = scope
  const adoptHandoff = async (): Promise<string | undefined> => {
    if (handoffFile === undefined) return undefined
    const next = await readSessionHandoff(handoffFile)
    if (next === undefined || next === identity.id) return undefined
    const previous = identity.id
    const { hostRecords, native } = options
    if ("leaves" in hostRecords) {
      await hostRecords.leaves?.(previous, next, vars.heldRole)
    }
    const isEnded = (await native.startsNew?.(previous, next)) === true
    const isResumed = vars.sessionEnd !== undefined && vars.sessionEnd !== "clear"
    const cameFrom = isResumed ? undefined : await sessionBefore(next)
    const isFork = (await readForkedFrom(handoffFile, next)).includes(previous)
    if (vars.shuttingDown) return undefined
    const leaving = vars.recorded
    const leavingWriter = vars.followWriter
    void saveFollowed()
    if (!isFork) {
      userTopics.clear()
      topicTurns.forgetFollowTimes()
    }
    vars.isForkUnsaved = isFork
    vars.restored = undefined
    vars.sessionLeft.resolve()
    vars.sessionLeft = Promise.withResolvers<void>()
    vars.followWriter = undefined
    vars.recorded = undefined
    vars.recordDelivery = undefined
    vars.tellUntold = undefined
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
    noteRoleTransfer({ vars, previous })
    native.useStream(NO_CONNECTION)
    options.adopted?.(previous, next)
    vars.directSubject = legacyAgentSubject(next)
    const retire = (): void => {
      if (leaving === undefined) return
      void Promise.resolve(leavingWriter?.idle())
        .then(() => moved.promise)
        .then(() => retireRecords(leaving))
        .catch(() => retireRecords(leaving))
    }
    later.native.leave(isCleared || isEnded ? { role: vars.heldRole } : undefined, retire)
    void leavingWriter?.idle().then(() => {
      if (vars.followWriter === leavingWriter) return
      if (vars.followWriters.get(previous) === leavingWriter) vars.followWriters.delete(previous)
    })
    forgetBrokerSession(previous)
    restoreTurns()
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
  readonly vars: Pick<ChannelSessionState, "recordRouting" | "sessionEnd">
  readonly event: ModEvent
}

function observeTurnEvent(context: TurnEventContext): void {
  const { vars, event } = context
  if (event.kind === "session-end") vars.sessionEnd = event.reason
  vars.recordRouting?.router.observe(event)
}

interface TurnRowContext extends TurnRoutingContext {
  readonly row: string
}

function turnMessageOf(context: TurnRowContext): string | undefined {
  return context.vars.recordRouting?.state.messageOf(context.row)
}

interface NativeHostScope extends ChannelSetupPart, FollowsPart, RecordRestorePart {
  readonly later: ChannelSessionLater
  readonly requestHeartbeat: () => void
  readonly awaitsRole: RoleRecordPart["awaitsRole"]
}

function nativeChannelHost(
  options: DispatchSessionOptions,
  scope: NativeHostScope,
): NativeChannelHost {
  const { native } = options
  const { vars, later, identity, sessionStderr, deliveryReply, userTopics, refusedFollows } = scope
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
      }),
    removals: () => ({
      ...later.removalFollows,
      dispatch: async (ms) => await options.dispatch?.(ms),
      followed: userTopics,
      async takeOut(topics) {
        later.removalFollows.drop(topics)
      },
      log,
    }),
    recordOf: native.recordOf ?? scope.recordOf,
    left: async (sessionID) =>
      vars.resumed === sessionID ? [] : await readLeftSessions(options.stateDirectory, sessionID),
    began: scope.takeOverFollows,
    ended(topics) {
      refusedFollows.refuse(topics, NO_LONGER_LISTED)
      scope.endFollows(topics)
    },
    knownTopics: () => vars.followWriter?.knownTopics() ?? [],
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
  const turnRestorePart = installTurnRestore(options, channelSetupPart, vars)
  const followsPart = installFollows(options, channelSetupPart, vars, later)
  const recordRestorePart = installRecordRestore(
    options,
    { ...channelSetupPart, ...turnRestorePart },
    vars,
    later,
  )
  const { openSession } = installSessionOpening(
    options,
    { ...channelSetupPart, ...recordRestorePart },
    vars,
    later,
  )
  const roleRecordPart = installRoleRecord(
    options,
    { ...channelSetupPart, ...followsPart },
    vars,
    later,
  )
  const { adoptHandoff } = installSessionAdoption(
    options,
    { ...channelSetupPart, ...turnRestorePart },
    vars,
    later,
  )
  const {
    identity,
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
    followedTopics,
    saveFollowed,
    restoreTurns,
    refusedFollows,
    takeSavedFollows,
    releaseTopics,
    registryOrNone,
    withoutPath,
    register,
    rememberRole,
    moveRole,
    giveBackLeft,
    restoreRole,
    leftSession,
    reassertRole,
    transferRole,
    awaitsRole,
  } = { ...channelSetupPart, ...turnRestorePart, ...followsPart, ...roleRecordPart }
  let shutdownStarted = false
  let endHeartbeats = (): void => undefined
  const endTraffic = (): void => {
    vars.shuttingDown = true
    endHeartbeats()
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

  let heartbeatInFlight = false
  let heartbeatRequested = false
  let outageReported = false
  let retry: ReturnType<typeof setTimeout> | undefined
  const retrySoon = (): void => {
    clearTimeout(retry)
    retry = setTimeout(
      () => void heartbeat(true),
      HEARTBEAT_RETRY_MIN_MS + Math.random() * HEARTBEAT_RETRY_SPREAD_MS,
    )
  }
  const heartbeat = async (isRetry = false): Promise<void> => {
    if (vars.shuttingDown) return
    void vars.tellUntold?.()
    if (heartbeatInFlight) return
    heartbeatInFlight = true
    clearTimeout(retry)
    try {
      const handedOffFrom = await serialized(async () =>
        vars.shuttingDown ? undefined : await adoptHandoff(),
      )
      try {
        await register()
      } catch (error) {
        vars.registrationFailed = true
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
      })
      vars.registrationFailed = false
      outageReported = false
    } catch (error) {
      if (vars.shuttingDown) return
      if (!isRetry) retrySoon()
      if (outageReported) return
      outageReported = true
      sessionStderr(
        `envoy-channel: registry heartbeat failed (${messageFor(error)}); retrying at the next heartbeat\n`,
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
  later.native = createNativeChannel(
    nativeChannelHost(options, {
      ...channelSetupPart,
      ...followsPart,
      ...recordRestorePart,
      later,
      requestHeartbeat,
      awaitsRole,
    }),
  )

  restoreTurns()
  vars.cameFrom = handoffFile === undefined ? undefined : await sessionBefore(identity.id)
  vars.startOpening = openSession()
  await vars.startOpening.catch(() => undefined)
  await register().catch((error: unknown) => {
    vars.registrationFailed = true
    sessionStderr(
      `envoy-channel: the first registration failed (${messageFor(error)}); the next heartbeat retries\n`,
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
    if (vars.registrationFailed) retrySoon()
    const heartbeatTimer = setInterval(() => {
      void heartbeat()
    }, options.heartbeatMs)
    const unwatchHandoffFile = watchHandoffFile({ handoffFile, requestHeartbeat })
    endHeartbeats = () => {
      clearInterval(heartbeatTimer)
      clearTimeout(retry)
      unwatchHandoffFile()
    }
  }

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
    topics: followedTopics,
    role() {
      if (vars.roleTransferFrom !== undefined) return "not known"
      return vars.heldRole === undefined ? "none" : "held"
    },
    follow: (topics) =>
      refusedFollows.during(async (refused) => {
        refuseWhileStopping("envoy_subscribe")
        const sessionID = identity.id
        const reading = takeSavedFollows()
        const { requested, followedBefore, fresh } = userTopics.follow(topics, vars.directSubject)
        const askedAt = Date.now()
        const asked = topicTurns.wait(requested, askedAt)
        topicTurns.follow(requested, askedAt, asked.turn)
        asked.end()
        const isChanged = userTopics.ask(topics) || fresh.length > 0
        later.native.changed(requested, "follow")
        const waiting = later.native.waiting()
        const isSavedAgain = fresh.length === requested.length || (await reading) === undefined
        if (fresh.length < requested.length && isSavedAgain) {
          waiting.savedIn(vars.followWriter?.knownTopics() ?? [])
        }
        let isSaved = !isChanged || (await saveFollowed())
        const sameSession = (): void => {
          if (identity.id !== sessionID) {
            throw new Error("the session changed before the follow reached Envoy")
          }
        }
        let error: string | undefined
        try {
          sameSession()
          await register()
          sameSession()
          if (vars.shuttingDown) throw new Error("this session is stopping, so it registers nothing")
          if (!later.native.stands()) throw withoutPath()
        } catch (failure) {
          error = messageFor(failure)
        }
        const stays = identity.id === sessionID
        if (isChanged && stays) isSaved = (await saveFollowed()) || isSaved
        return subscribeAnswer({
          requested: stays ? requested : [],
          followedBefore,
          refused,
          warnings: isSaved && isSavedAgain ? [] : [FOLLOW_NOT_SAVED],
          error,
        })
      }),
    async unfollow(topics) {
      refuseWhileStopping("envoy_unsubscribe")
      const requested = topics === undefined ? [...userTopics] : userTopics.endedBy(topics)
      const answered = {
        named: topics === undefined ? undefined : requested,
        inbox: vars.directSubject,
        role: vars.heldRole,
      }
      const removed = requested.filter((topic) => userTopics.delete(topic))
      if (removed.length === 0) return unsubscribeAnswer({ ...answered, removed })
      const unregistered = removed.filter((topic) => !topic.startsWith(ROLE_TOPIC_PREFIX))
      later.native.changed(unregistered, "unfollow")
      const unsubscribing = releaseTopics(unregistered).then(() => undefined, messageFor)
      const isSaved = await saveFollowed()
      const error = await unsubscribing
      return unsubscribeAnswer({
        ...answered,
        removed,
        warnings: isSaved ? [] : [FOLLOW_NOT_SAVED],
        error,
      })
    },
    onRoleRegained(hook) {
      rememberRegainHook({ vars, hook })
    },
    capabilitiesChanged() {
      if (!vars.shuttingDown) later.native.deliveryModesChanged()
    },
    observe(event) {
      observeTurnEvent({ vars, event })
    },
    messageOf(row) {
      return turnMessageOf({ vars, row })
    },
    async rememberRole(role, isWanted) {
      await serialized(() => rememberRole(role, isWanted))
    },
    async whileClaiming(role, claim, sessionID = identity.id) {
      return await moveRole({ role, sessionID }, claim)
    },
    async ensureRegistered() {
      if (!later.native.stands()) await register()
    },
    stopping() {
      return vars.shuttingDown
    },
    registry: registryOrNone,
    async shutdown() {
      if (shutdownStarted) return
      shutdownStarted = true
      turnStopLifetime?.abort()
      void saveFollowed()
      const writers = Array.from(vars.followWriters)
      endTraffic()
      const { native } = later
      const answersBy = Date.now() + STOP_ANSWERS_WAIT_MS
      const settleBy = Date.now() + SHUTDOWN_SETTLE_MS
      const savedBy = Date.now() + (options.savesAtStopMs ?? SHUTDOWN_SETTLE_MS)
      const registered = settledWithin(vars.registryWrites, SHUTDOWN_SETTLE_MS)
      await settledWithin(native.close(), SHUTDOWN_SETTLE_MS)
      const savingFollows =
        vars.recorded === undefined ? undefined : native.saveFollows(vars.recorded)
      await endRecords(
        { saves: [...writers.map(([, writer]) => writer.idle()), savingFollows] },
        { settleBy, savedBy, answersBy },
      )
      await registered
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
}
export async function executeEnvoyTool(
  runtime: ChannelToolRuntime,
  name: string,
  input: unknown,
): Promise<unknown> {
  const { identity } = runtime
  const { registry } = runtime.session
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
      const sessionID = identity.id
      return await runtime.session.whileClaiming(role, async (released) => {
        const result = await registry().setRole({ sessionID, role })
        refuseClaimWhileStopping(runtime.session, role)
        if (!result.claimed) throw new Error(`role ${role} is held by ${result.holder}`)
        logRoleClaimWarnings(warnOnStderr, role, sessionID, result.warnings)
        await runtime.session.rememberRole(role)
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

const LEGION_PANE_OFF =
  "this plugin brings no message to a Claude Code that Legion starts; Envoy's own program envoy-agent brings them where it runs beside the agent"

export async function runEnvoyChannelServer(nativePath: NativeBuild): Promise<void> {
  const directory = projectDirectory()
  const pane = await legionPane(process.env)
  let stopping = false
  const serverStderr = gatedStderr(() => stopping)
  const logLegionLine = (line: string): void => {
    if (!stopping) logLegion(line)
  }
  const paneServer = { stopping: () => stopping, log: logLegionLine }
  const configFile = sessionConfigFile("claude", process.env)
  const { dispatch, envoy, notice } = await sessionSettings(configFile, process.env, {
    cwd: directory,
    session: () => identity.id,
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
  const claudeStartedAt = processStartedAt(process.ppid, Date.now())
  const hostRecords = sessionHostRecords({
    served: identity.id,
    transcript: claudeRuntimeId,
    configDir,
    requiresKeeper:
      pane?.launcherSaves === true ||
      configuredValue(process.env[CLAUDE_SAVE_SOCKET]) !== undefined,
  })
  const notifier = claudeNotifier(claude)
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
  const stop = (): void => {
    if (stopping) return
    stopping = true
    booting.abort()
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

  const router = (
    state: UserTurnState,
    reply: UserTurnRouterOptions["reply"],
    taken: UserTurnRouterOptions["taken"],
    tell: TellSession,
    records: ClaudeRecordRuntime,
  ): UserTurnRouter => {
    const options: ClaudeUserTurnRouterOptions = {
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
      records,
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

  let connection: ChannelConnection = NO_CONNECTION
  const nativeOptions = (servers: NatsServers): NativeSessionOptions => ({
    ...nativePath,
    servers,
    ...nativeDial({
      name: channelConnectionName(
        `claude-envoy-channel-${identity.id}`,
        bundlePath,
        packageName,
      ),
      warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
      useStream(next) {
        connection = next
        agentStream?.useConnection(next)
      },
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
    const inboundOff = (why: string): ChannelSession => {
      stampOnce(() => identity.id)
      return inboundOffChannelSession({
        identity,
        stateDirectory,
        why,
        client,
        stopping: () => stopping,
      })
    }
    if ("off" in inbound) {
      session = inboundOff(inbound.off)
    } else if (pane !== undefined || inboxSocket !== undefined || hostRecords === undefined) {
      const why =
        hostRecords === undefined
          ? `ENVOY_SESSION_ID names session ${identity.id}, and Claude Code runs session ${claudeRuntimeId}, so this plugin cannot read what that session was shown`
          : LEGION_PANE_OFF
      serverStderr(
        `envoy-channel: Envoy's inbound messages are off: ${why}; the Envoy tools still work\n`,
      )
      session = inboundOff(why)
    } else {
      starting = "it registers this session with Envoy"
      const started = await startChannelSession(
        {
          identity,
          notifier,
          hostRecords: { ...hostRecords, claudeStartedAt },
          askedFile: configuredValue(process.env[ASKED_FILE_VAR]),
          clockOffset: () => serverClock.offset(),
          claudeStop: {
            inboxSocket,
            stopSocket,
            ...(inbox === undefined ? {} : { inbox }),
            ...(paneInput === undefined ? {} : { tmux: { pane: paneInput, mod: claude } }),
            ...(phaseHook === undefined ? {} : { bridgeSettled: phaseHook.bridgeStopSettled }),
          },
          router,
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
          adopted: (previous, next) => {
            if (agentStream === undefined) paneCards?.move(next)
            else agentStream.sessionAdopted(previous, next)
          },
          replaced: () => replaced.abort(),
          native: nativeOptions(inbound.servers),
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
        if (stopping) return
        const followsSessionId = configuredValue(overrideSessionId) === undefined
        agentStream = startAgentStream({
          connection,
          liveView: true,
          warn: (text) => serverStderr(`envoy-channel: ${text}\n`),
          followsSessionId,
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
    runtime = { identity, client, session }
    if (pane !== undefined && daemon !== undefined && !stopping) {
      claim = startLegionClaim({
        pane,
        sessionID: identity.id,
        daemon,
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
    stop()
    await stopped.promise
    await linking
    await modLink?.close().catch(() => undefined)
    await server.close().catch(() => undefined)
  }
}

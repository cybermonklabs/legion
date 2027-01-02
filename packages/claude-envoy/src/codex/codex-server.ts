import { type ChildProcess, spawn } from "node:child_process"
import { existsSync, unwatchFile, watchFile } from "node:fs"
import { rm } from "node:fs/promises"
import { homedir } from "node:os"
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import {
  ASK_COMPARISON_WAIT_MS,
  DELIVERY_CAPABILITIES,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { envoyNoticeText } from "@legion/envoy-client/delivery-ledger"
import {
  commandAt,
  commandLine,
  MULTI_WORD_COMMANDS,
  retiredCommand,
  retiredCommandRefusal,
} from "@legion/envoy-client/dispatch-command"
import {
  type ActiveDispatchConfig,
  activeDispatchSettings,
} from "@legion/envoy-client/dispatch-config"
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
} from "@legion/envoy-client/dispatch-http"
import {
  sessionDirectory as dispatchSessionDirectory,
  registeredCodexSession,
} from "@legion/envoy-client/dispatch-session-directory"
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state"
import { type PathServers, SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { messageFor } from "@legion/envoy-client/errors"
import { followRefusal } from "@legion/envoy-client/host/follow-answers"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { type NativeBuild, nativeWayServers } from "@legion/envoy-client/host/native-build"
import { tellsPathLoss } from "@legion/envoy-client/host/path-loss"
import { wasNative } from "@legion/envoy-client/host/records-native"
import { type RecordsOutage, recordsOutage } from "@legion/envoy-client/host/records-outage"
import { relayAlone } from "@legion/envoy-client/host/transport-path"
import { settledWithin } from "@legion/envoy-client/registration-lane"
import {
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionSettings,
} from "@legion/envoy-client/session-settings"
import { createCommandScope, type ShellHostAdapter } from "@legion/envoy-client/shell-host"
import {
  createEnvoyClient,
  newClientInstanceID,
  withoutCredentialOncePerSession,
} from "@legion/envoy-client/transport"
import { shellCommandMessage } from "@legion/envoy-client/typed-shell"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import {
  CallToolRequestSchema,
  ListToolsRequestSchema,
  type ToolAnnotations,
} from "@modelcontextprotocol/sdk/types.js"
import { connect } from "@nats-io/transport-node"
import { z } from "zod"
import {
  name as CODEX_PACKAGE_NAME,
  version as CODEX_PACKAGE_VERSION,
} from "../../codex/package.json" with { type: "json" }
import {
  admittingMoves,
  type ChannelInbound,
  channelReopener,
  closeUnstartedConnection,
  dialChannelInbound,
  sessionAdmission,
} from "../channel-connection"
import type { ChannelConnection } from "../channel-topics"
import type { ClaudeRecordRuntime } from "../claude-record-delivery"
import { configuredValue, pluginDataDirectory } from "../claude-session"
import {
  type ChannelNotification,
  type ChannelNotifier,
  type ChannelSession,
  type ChannelToolRuntime,
  channelToolDefinitions,
  executeEnvoyTool,
  MCP_SERVER_INFO,
  mcpResult,
  type OpenHostRecords,
  startChannelSession,
} from "../envoy-channel-server"
import { inboundOffChannelSession } from "../envoy-off"
import { type HostEnvironment, hostProcessEnv } from "../host-process-env"
import { channelConnectionName, installedPluginVersion } from "../installed-build"
import {
  acceptManagedCodexAdmission,
  attemptManagedCodexAdmission,
  completeCodexHookNews,
  confirmCodexHookTake,
  forgetManagedCodexAcceptance,
  hasPendingCodexHookTake,
  isCodexReminder,
  type ManagedCodexHandoff,
  type PhaseSource,
  prepareManagedCodexHandoff,
  readCodexPhaseNews,
  readManagedCodexHandoff,
  readManagedCodexHandoffsOf,
  readPreparedCodexHandoffs,
  recordManagedCodexNativeTake,
  releaseCodexHookTake,
  retainManagedCodexAcceptance,
  retryManagedCodexAdmission,
  returnCodexHookTake,
} from "../legion/codex-phase-news"
import { codexRoleAttachment, readCodexThreadMarker } from "../legion/codex-role-binding"
import type { NativeSessionOptions } from "../native-channel"
import { nativeDial } from "../native-dial"
import { NO_CONNECTION } from "../native-stream"
import { SessionIdentity } from "../session-identity"
import { sessionTitle } from "../session-title"
import { StartupDeferral } from "../startup-deferral"
import { gatedStderr } from "../stop-gates"
import { readKeptSourcesSync, statedSources } from "../transcript-sources"
import { type CodexAgentStream, startCodexAgentStream } from "./codex-agent-stream"
import {
  askSideQuestion,
  type CodexCommand,
  codexProcessEnv,
  codexRelayDeliveryWasHandled,
  codexRelayPhaseSource,
  readCodexRelayDelivery,
} from "./codex-cli"
import {
  type CodexInboxHandoff,
  createCodexDelivery,
  isKeptHandoffOf,
  type ManagedHandoffs,
} from "./codex-delivery"
import { followRollout } from "./codex-history"
import {
  type CodexHostRecords,
  codexHostRecordsFile,
  createCodexHostRecords,
} from "./codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  discardWaiting,
  gapLineShown,
  hookTakeState,
  inboxItemName,
  putInbox,
  retryHookTake,
  withRepeatOf,
} from "./codex-inbox"
import { type CodexLeftRecords, codexLeftRecords } from "./codex-left-records"
import { codexMailHarness } from "./codex-mail-harness"
import { giveMovedMessage } from "./codex-moved-message"
import {
  acceptingCodexOwner,
  type CodexServerEntry,
  codexServersDirectory,
  currentOwner,
  hasSeparateStandby,
  hasStandbyServer,
  markCodexServerStopping,
  stillOwner,
  unregisterServer,
  waitForOwnership,
} from "./codex-owner"
import {
  beginStop,
  onStop,
  processStarted,
  processStartedAt,
  processStartedLater,
} from "./codex-process-reads"
import { takeOverCodexRecords } from "./codex-record-takeover"
import { lastTurnNames, personBeganAt } from "./codex-rollouts"
import {
  codexRuntime,
  codexRuntimesDirectory,
  holdCodexRuntime,
  putBackInstall,
} from "./codex-runtime"
import {
  type CodexSessionRecord,
  codexEndedFile,
  codexHome,
  codexPluginDataDirectory,
  codexSessionRecordFile,
  noteSharedCodexNative,
  publishSharedCodexRegistration,
  readCodexSessionRecord,
  readSharedCodexState,
  reclaimEndedSharedCodexRecords,
  recordOfProcess,
  recordSharedCodexRegistration,
  type SharedCodexState,
  sessionEnded,
  sharedAppServer,
  sharedAppServerExit,
  sharedAppServerLater,
  sharedCodexRecordActive,
  sharedCodexRecordFile,
  wasSharedCodexNative,
  watchRecord,
} from "./codex-session-record"
import { codexSessionsBefore } from "./codex-sessions-before"
import { type CodexShellState, createCodexShellAdapter } from "./codex-shell-adapter"
import { codexSourceReads, SOURCE_MAX_MS } from "./codex-source-reads"
import {
  codexStandbyInstallRoot,
  codexStandbyLogFile,
  spawnCodexEnvoyStandby,
} from "./codex-standby"
import { ThreadStartBackoff } from "./codex-start-backoff"
import { decideMove, type SessionStanding } from "./codex-take-rule"
import { type CodexAdds, codexAdds, codexTakes } from "./codex-takes"
import { hasCodexHostRecords, threadIdShape } from "./codex-thread-id"
import { callSharedCodexTool, serveSharedCodexTools } from "./codex-tool-link"
import { findTranscript, latestTurnCwd, type TranscriptFollower } from "./codex-transcript"
import { createCodexUserTurnRouter } from "./codex-user-turns"
import { ownDispatchCommand } from "./dispatch-command-env"

const CODEX_INSTRUCTIONS =
  "Use Envoy tools to message sessions, subscribe to events or manage role claims. " +
  "For Dispatch work, including asks, use the `dispatch` tool. Load the `using-dispatch` skill for the workflow."

const RECORD_POLL_MS = 250
export const SAVES_AT_STOP_MS = 1_500
const ROLLOUT_SCAN_MS = 5_000
const INSTALL_POLL_MS = 1_000

const SHUTDOWN_STANDBY_START_MS = 5_000

const STANDBY_EMPTY_GRACE_MS = 2_000
const STANDBY_LIFETIME_POLL_MS = 500

const TRANSCRIPT_CATCH_UP_MS = 1_000

const CODEX_CAPABILITIES = DELIVERY_CAPABILITIES

const DispatchToolArguments = z.object({
  args: z.array(z.string()),
  stdin: z.string().optional(),
})

export function sharedToolCall(
  thread: string | undefined,
  name: string,
  args: unknown,
): { readonly thread: string; readonly name: string; readonly args: unknown } {
  if (thread === undefined) throw new Error("Codex did not identify the calling thread")
  return { args, name, thread }
}

const NOT_STARTED_NOTE =
  "this session's Envoy side starts once Codex records the session at its first prompt; a fork or an ephemeral session, which keeps no transcript, is never registered"

const OTHER_THREAD_NOTE =
  "this codex process serves one Envoy session at a time, and another of its threads is that session now; this thread's Envoy tools work again once a person has sent a prompt in it, and the dispatch tool works now"

const EARLIER_THREADS =
  "the list of this session's earlier Codex threads, so a message that only they show can show again"

const OWNER_RECHECK_MS = 5_000

export const CODEX_ENVOY_USER_AGENT = `codex-envoy/${CODEX_PACKAGE_VERSION}`

export function codexDispatchClient(
  active: ActiveDispatchConfig,
  ms: number,
  fetchImpl: typeof fetch = fetch,
): DispatchClient {
  return new DispatchClient(active.url, active.credential, fetchImpl, {
    deadlineMs: ms,
    userAgent: CODEX_ENVOY_USER_AGENT,
  })
}

function codexSessionDispatch(
  configFile: SessionConfigFile,
  cwd: string,
  session: string | (() => string),
  namesPath: boolean,
): (ms: number) => Promise<DispatchClient | undefined> {
  return async (ms) => {
    const { dispatch } = await sessionDispatchSettings(configFile, process.env, {
      cwd,
      session,
      namesPath,
    })
    const active = activeDispatchSettings(dispatch)
    return active === null ? undefined : codexDispatchClient(active, ms)
  }
}

export function codexCardNotifier(
  deliver: (item: CodexInboxItem, deliveryKey?: string, about?: string) => Promise<void>,
): ChannelNotifier {
  const give = async (
    notification: ChannelNotification,
    deliveryKey?: string,
  ): Promise<undefined> => {
    const { content, eventId, dispatchMessageId, identity, status, session, line, cameBy, shell } =
      notification
    const item: CodexInboxItem = {
      content,
      ...(eventId === undefined ? {} : { eventId }),
      ...(dispatchMessageId === undefined ? {} : { cardDispatchMessageId: dispatchMessageId }),
      ...(identity === undefined ? {} : { cardIdentity: identity }),
      ...(status === true ? { status } : {}),
      ...(shell === true ? { shell } : {}),
      ...(notification.githubWithheld === true ? { githubWithheld: true } : {}),
      ...(line === undefined ? {} : { line }),
      ...(cameBy === undefined ? {} : { cameBy }),
    }
    await deliver(item, deliveryKey, session)
  }
  return { notification: give, card: give }
}

function codexShellContextInject(
  state: CodexShellState,
  notifier: ChannelNotifier,
): (sessionId: string, report: string, messageId: string) => Promise<void> {
  return async (sessionId, report, _messageId) => {
    if (!state.isThreadOpen(sessionId)) {
      throw new Error("shell context inject skipped: thread is no longer open")
    }
    const text = shellCommandMessage(report)
    await notifier.notification({ content: text, status: true, shell: true })
    if (!state.isThreadOpen(sessionId)) {
      const message = "shell context inject landed after thread ended"
      throw new Error(message)
    }
  }
}

export function createCodexShellHostAdapter(
  state: CodexShellState,
  notifier: ChannelNotifier,
  hostEnv: HostEnvironment,
): ShellHostAdapter {
  return createCodexShellAdapter(
    state,
    { onContextInject: codexShellContextInject(state, notifier) },
    hostEnv,
  )
}

export function callingThread(meta: unknown): string | undefined {
  if (typeof meta !== "object" || meta === null || !("threadId" in meta)) return undefined
  const thread = meta.threadId
  return typeof thread === "string" && threadIdShape(thread) ? thread : undefined
}

export function dispatchToolDefinition() {
  return {
    description:
      "Run allowed Dispatch commands as this session, outside Codex's sandbox. Read the command output and exit code. " +
      'Use `args: ["--help"]` to list CLI commands, including some this tool refuses. ' +
      "Use `dispatch proxy` and `dispatch login` only in a terminal outside this tool. " +
      "This tool refuses commands that start a process you name, change shared sign-in, write to a host path you name or print a credential. " +
      "`dispatch api` accepts only GET here. Omit `--method` and `--method-file`. " +
      "`dispatch result` records this session's issue check, not a project job. Omit `--project` and `--project-file`. " +
      "Dispatch exits 0 on success, 1 on refusal or failure, and 2 for invalid usage, session or configuration. " +
      "The wrapper also reports 2 if it rejects the call, cannot start Dispatch, or the process stops by signal. " +
      "Read the diagnostic. If it says `stopped by`, check whether any write took effect before retrying. " +
      "Retry a read that returns `ANSWER_NOT_KEPT`. " +
      "If `dispatch issue blocker add` or `dispatch issue blocker remove` exits 1, check the issue before retrying. The write may have succeeded.",
    inputSchema: {
      properties: {
        args: {
          description:
            'Pass each argument after `dispatch` as one item. For example, use `["search", "--query", "merge queue"]`.',
          items: { type: "string" },
          type: "array",
        },
        stdin: {
          description:
            "Pass text on standard input when a flag reads `-`, for example `--body-file -`.",
          type: "string",
        },
      },
      required: ["args"],
      type: "object",
    },
    name: "dispatch",
  }
}

const DISPATCH_TOOL_TIMEOUT_MS =
  2 * DISPATCH_TOOL_DEADLINE_MS +
  ASK_COMPARISON_WAIT_MS +
  DISPATCH_WRITE_RETRY.runWithinMs +
  DISPATCH_WRITE_RETRY.silenceMs

export interface DispatchToolCommand {
  readonly process: string | null
  readonly signIn: string | null
  readonly hostFile: string | null
  readonly secret: string | null
  readonly refusedOptions?: Readonly<Record<string, string>>
  readonly noExtraArgs?: true
}

const SESSION_COMMAND: DispatchToolCommand = {
  hostFile: null,
  process: null,
  secret: null,
  signIn: null,
}

const LEGION_AGENT_COMMAND: DispatchToolCommand = {
  ...SESSION_COMMAND,
  signIn:
    "signs its request to the Legion daemon with the key of a process that Legion started, and an agent that Legion started runs it in its shell",
}

const API_WRITE_REASON =
  "it can send a write whose body names another session as actor; use the named dispatch command for writes, or omit --method to send a GET"
const JOB_RESULT_REASON =
  "it records a CI job result outside the calling session; omit --project to record an issue check result as this session"

export const DISPATCH_TOOL_COMMANDS: Readonly<Record<string, DispatchToolCommand>> = {
  "accept-suggestion": SESSION_COMMAND,
  agent: SESSION_COMMAND,
  answer: SESSION_COMMAND,
  answers: SESSION_COMMAND,
  api: {
    ...SESSION_COMMAND,
    refusedOptions: {
      "--method": API_WRITE_REASON,
      "--method-file": API_WRITE_REASON,
    },
  },
  "architecture-source": SESSION_COMMAND,
  "architecture-sync": SESSION_COMMAND,
  artifact: SESSION_COMMAND,
  "artifact-delete": SESSION_COMMAND,
  "artifact-rename": SESSION_COMMAND,
  "artifact-restore": SESSION_COMMAND,
  ask: SESSION_COMMAND,
  check: SESSION_COMMAND,
  claim: SESSION_COMMAND,
  comment: SESSION_COMMAND,
  config: SESSION_COMMAND,
  "declare-wait": SESSION_COMMAND,
  "delete-comment": SESSION_COMMAND,
  "delete-message": SESSION_COMMAND,
  "delivery-rank": SESSION_COMMAND,
  deploy: SESSION_COMMAND,
  deploys: SESSION_COMMAND,
  "doc-edit": SESSION_COMMAND,
  "doc-read": SESSION_COMMAND,
  "edit-ask": SESSION_COMMAND,
  "edit-comment": SESSION_COMMAND,
  "edit-message": SESSION_COMMAND,
  "envoy-credential": {
    hostFile: null,
    process: null,
    secret:
      "prints this machine's live Envoy credential, which the tool's answer would carry into the model's context",
    signIn: null,
  },
  follow: SESSION_COMMAND,
  followers: SESSION_COMMAND,
  "handoff-read": SESSION_COMMAND,
  "handoff-write": SESSION_COMMAND,
  inbox: SESSION_COMMAND,
  issue: SESSION_COMMAND,
  "issue blocker add": SESSION_COMMAND,
  "issue blocker remove": SESSION_COMMAND,
  "issue close": LEGION_AGENT_COMMAND,
  "issue-update": SESSION_COMMAND,
  issues: SESSION_COMMAND,
  limits: SESSION_COMMAND,
  login: {
    hostFile:
      "replaces the shared device-login file (AGENT_SECRETS_DEVICE_LOGIN_FILE or ~/.config/legion/device-login.json) with a new sign-in",
    process: null,
    secret: null,
    signIn:
      "replaces the machine's shared device sign-in at the secrets broker for every session on this host",
  },
  "merge-bot-shadow": SESSION_COMMAND,
  "merge-bot-staging": SESSION_COMMAND,
  message: SESSION_COMMAND,
  milestone: SESSION_COMMAND,
  "next-issue": SESSION_COMMAND,
  "open-asks": SESSION_COMMAND,
  "parent-approve": SESSION_COMMAND,
  "plan-approve": SESSION_COMMAND,
  "plan register": LEGION_AGENT_COMMAND,
  plans: SESSION_COMMAND,
  priorities: SESSION_COMMAND,
  project: SESSION_COMMAND,
  projects: SESSION_COMMAND,
  proxy: {
    hostFile: "creates a unix socket on the host at the caller-named --socket path",
    process: "starts the caller-named command as a host process outside Codex's sandbox",
    secret: null,
    signIn: null,
  },
  read: SESSION_COMMAND,
  "reject-suggestion": SESSION_COMMAND,
  related: SESSION_COMMAND,
  "reopen-comment": SESSION_COMMAND,
  report: SESSION_COMMAND,
  "request-approval": SESSION_COMMAND,
  requirement: SESSION_COMMAND,
  "resolve-ask": SESSION_COMMAND,
  "resolve-comment": SESSION_COMMAND,
  result: {
    ...SESSION_COMMAND,
    refusedOptions: {
      "--project": JOB_RESULT_REASON,
      "--project-file": JOB_RESULT_REASON,
    },
  },
  results: SESSION_COMMAND,
  review: SESSION_COMMAND,
  search: SESSION_COMMAND,
  "send-to-agent": SESSION_COMMAND,
  "spec-form": SESSION_COMMAND,
  "spec-source": SESSION_COMMAND,
  "task start": {
    ...SESSION_COMMAND,
    noExtraArgs: true,
  },
  "task take": LEGION_AGENT_COMMAND,
  steps: SESSION_COMMAND,
  suggest: SESSION_COMMAND,
  unfollow: SESSION_COMMAND,
  whoami: SESSION_COMMAND,
}

export function dispatchCommandAllowed(entry: DispatchToolCommand): boolean {
  return (
    entry.process === null &&
    entry.signIn === null &&
    entry.hostFile === null &&
    entry.secret === null
  )
}

function toolSubcommand(args: readonly string[]): {
  readonly subcommand: string
  readonly rest: readonly string[]
} {
  const named = commandAt(args)
  if (named !== undefined && named.words > 1) {
    return { subcommand: named.command, rest: args.slice(named.words) }
  }
  const names = Object.values(MULTI_WORD_COMMANDS).map((name) => name.split(" "))
  const group = names.find(
    (words) => words.length > 2 && words.slice(0, -1).every((word, index) => args[index] === word),
  )
  if (group !== undefined) {
    const length = Math.min(group.length, args.length)
    return { subcommand: args.slice(0, length).join(" "), rest: args.slice(length) }
  }
  const pair = Object.keys(DISPATCH_TOOL_COMMANDS).find((name) => {
    const words = name.split(" ")
    return words.length === 2 && words.every((word, index) => args[index] === word)
  })
  if (pair !== undefined) return { subcommand: pair, rest: args.slice(2) }
  return { subcommand: args.slice(0, 1).join(" "), rest: args.slice(1) }
}

function retiredToolRefusal(name: string): string | undefined {
  const command = retiredCommand(name)
  if (command === undefined) return undefined
  if (command.method === undefined) return retiredCommandRefusal(command, { sessionId: undefined })
  const refusal = `dispatch ${name} was not called: this command is gone, and a Codex session cannot do its job.`
  if (command.comment === undefined) return refusal
  const comment = commandLine("dispatch_comment", { body: command.comment, issue: "DSP-1" })
  return `${refusal} With your own values in it, this comment leaves the text for a reader: ${comment}`
}

export function dispatchToolRefusal(args: readonly string[]): string | undefined {
  const [first] = args
  if (first === undefined || first === "--help") return undefined
  if (first.includes(" ")) {
    return `dispatch: pass each word of the subcommand as a separate element instead of ${JSON.stringify(first)}`
  }
  const retired = retiredToolRefusal(first)
  if (retired !== undefined) return retired
  const { subcommand, rest } = toolSubcommand(args)
  const entry = Object.hasOwn(DISPATCH_TOOL_COMMANDS, subcommand)
    ? DISPATCH_TOOL_COMMANDS[subcommand]
    : undefined
  if (entry === undefined) {
    if (subcommand === "start-task") {
      return "dispatch: start-task is no longer available; use dispatch task start"
    }
    return `dispatch: subcommand ${JSON.stringify(subcommand)} is not supported by Codex's dispatch tool. dispatch --help lists CLI commands, not this tool's allowed list; proxy and login require a terminal`
  }
  const reasons = [entry.process, entry.signIn, entry.hostFile, entry.secret].filter(
    (reason): reason is string => reason !== null,
  )
  if (reasons.length > 0) {
    return `dispatch: subcommand ${JSON.stringify(subcommand)} is not allowed through Codex's dispatch tool because it ${reasons.join("; and it ")}`
  }
  if (entry.noExtraArgs === true && rest.length > 0) {
    return `dispatch: ${subcommand} does not accept extra arguments`
  }
  if (entry.refusedOptions !== undefined) {
    for (const token of rest) {
      if (!token.startsWith("--")) continue
      const eq = token.indexOf("=")
      const flag = eq === -1 ? token : token.slice(0, eq)
      const reason = Object.hasOwn(entry.refusedOptions, flag)
        ? entry.refusedOptions[flag]
        : undefined
      if (reason !== undefined) {
        return `dispatch: ${subcommand} ${flag} is not allowed through Codex's dispatch tool because ${reason}`
      }
    }
  }
  return undefined
}

export function runDispatchCommand(
  script: string,
  args: readonly string[],
  stdin: string,
  options: { readonly cwd: string; readonly env: Record<string, string> },
): Promise<{ readonly code: number; readonly output: string }> {
  return new Promise((done) => {
    const child = spawn(
      process.execPath,
      ["--no-env-file", "--config=/dev/null", script, ...args],
      {
        cwd: options.cwd,
        env: options.env,
        stdio: ["pipe", "pipe", "pipe"],
      },
    )
    let output = ""
    const take = (chunk: Buffer): void => {
      output += chunk.toString()
    }
    child.stdout.on("data", take)
    child.stderr.on("data", take)
    const timer = setTimeout(() => child.kill("SIGKILL"), DISPATCH_TOOL_TIMEOUT_MS)
    child.on("error", (error) => {
      clearTimeout(timer)
      done({ code: 2, output: `dispatch: could not run ${script}: ${error.message}\n` })
    })
    child.on("close", (code, signal) => {
      clearTimeout(timer)
      done({
        code: code ?? 2,
        output: signal === null ? output : `${output}dispatch: stopped by ${signal}\n`,
      })
    })
    child.stdin.on("error", () => undefined)
    child.stdin.end(stdin)
  })
}

function stateDirectoryFor(pluginRoot: string): string {
  return (
    pluginDataDirectory(process.env, "codex") ??
    codexPluginDataDirectory(pluginRoot) ??
    join(
      configuredValue(process.env["XDG_STATE_HOME"]) ?? join(homedir(), ".local", "state"),
      "claude-envoy",
      "codex",
    )
  )
}

interface CodexBuild {
  readonly installRoot: string
  readonly installedBundle: string
  readonly directory: string
  readonly runningBundle: string
}

async function runningBuild(
  installRoot: string,
  stateDirectory: string,
  warn: (text: string) => void,
): Promise<CodexBuild> {
  const directory = process.cwd()
  const runningBundle = resolve(directory, process.argv[1] ?? "")
  const within = relative(directory, runningBundle)
  const here: CodexBuild = {
    directory,
    installRoot,
    installedBundle: resolve(installRoot, within),
    runningBundle,
  }
  if (directory !== installRoot) {
    if (dirname(directory) === codexRuntimesDirectory(stateDirectory)) {
      await holdCodexRuntime(directory).catch((error: unknown) => {
        warn(`could not hold ${directory}, the copy of this build it runs: ${messageFor(error)}`)
      })
    }
    return here
  }
  if (
    codexPluginDataDirectory(installRoot) === undefined ||
    within === "" ||
    within === ".." ||
    within.startsWith(`..${sep}`) ||
    isAbsolute(within)
  )
    return here
  try {
    const copy = await codexRuntime(installRoot, stateDirectory)
    process.chdir(copy)
    return { ...here, directory: copy, runningBundle: join(copy, within) }
  } catch (error) {
    warn(
      `could not copy this build out of Codex's plugin cache, so its dispatch tool, its deliveries and its standby fail once Codex deletes ${installRoot}: ${messageFor(error)}`,
    )
    return here
  }
}

async function codexRuntimeOptions(
  installRoot: string,
  codexPid: number,
  warn: (text: string) => void,
): Promise<CodexRuntimeOptions> {
  const stateDirectory = stateDirectoryFor(installRoot)
  const podSession = registeredCodexSession(process.env)
  const registrant = process.env["CODEX_ENVOY_POD_REGISTRATION_PID"]
  const refused = new Set<string>()
  return {
    adds: codexAdds(),
    build: await runningBuild(installRoot, stateDirectory, warn),
    codexPid,
    configFile: sessionConfigFile("codex", process.env),
    podSession,
    podRefusal:
      podSession === undefined || registrant === String(codexPid)
        ? undefined
        : `CODEX_ENVOY_POD_REGISTRATION_PID names ${registrant === undefined ? "no process" : `process ${registrant}`}, not this Codex (process ${codexPid}): only the Codex the pod's launcher started registers the pod session and receives its messages`,
    stateDirectory,
    warn,
    recordRefused: (reason) => {
      if (refused.has(reason)) return
      refused.add(reason)
      warn(reason)
    },
  }
}

function keepInstall(build: CodexBuild, warn: (text: string) => void): void {
  if (build.directory === build.installRoot) return
  const { directory, installRoot } = build
  const backoff = new ThreadStartBackoff()
  let looking = false
  const poll = setInterval(() => {
    if (looking || !backoff.mayStart(installRoot)) return
    looking = true
    void putBackInstall(directory, installRoot)
      .then(
        () => backoff.ended(installRoot),
        (error: unknown) => {
          const wait = backoff.failed(installRoot, directory, performance.now())
          warn(
            `could not put back ${installRoot}, which Codex deleted, so this session's hooks fail: ${messageFor(error)}; trying again in ${Math.round(wait / 1000)} s`,
          )
        },
      )
      .finally(() => {
        looking = false
      })
  }, INSTALL_POLL_MS)
  poll.unref()
  onStop(() => clearInterval(poll))
}

function waitForRecord(
  file: string,
  started: Promise<string | undefined>,
  signal: AbortSignal,
  ended: (sessionId: string) => Promise<boolean>,
  refused: (reason: string) => void,
): Promise<CodexSessionRecord | undefined> {
  return new Promise((done) => {
    const look = (): void => {
      void readCodexSessionRecord(file, refused)
        .then(async (record) => {
          if (record === undefined || !recordOfProcess(record, await started)) return
          if (await ended(record.session_id)) return
          unwatchFile(file, look)
          done(record)
        })
        .catch(() => undefined)
    }
    watchFile(file, { interval: RECORD_POLL_MS }, look)
    signal.addEventListener("abort", () => {
      unwatchFile(file, look)
      done(undefined)
    })
    look()
  })
}

function codexEnvoyTool(
  tool: ReturnType<typeof channelToolDefinitions>[number] & { annotations?: ToolAnnotations },
) {
  if (tool.name === "envoy_whoami")
    return { ...tool, annotations: { ...tool.annotations, readOnlyHint: true } }
  // Codex can refuse the call before this server has a chance to explain the result.
  if (tool.name === "envoy_send")
    return {
      ...tool,
      description: `${tool.description} If Codex says "MCP tool call requires approval, but approval policy is never", report the message as unsent. A permission change during a turn may take effect only on the next turn. Confirm authorization before retrying.`,
    }
  return tool
}

interface Observed<T> {
  known?: { readonly value: T }
  readonly waiters: Set<(value: T) => void>
}

function observe<T>(fact: Promise<T>, stopped: () => boolean): Observed<T> {
  const observed: Observed<T> = { waiters: new Set() }
  void fact.then((value) => {
    if (stopped()) return
    observed.known = { value }
    for (const waiter of observed.waiters) waiter(value)
    observed.waiters.clear()
  })
  return observed
}

export async function runCodexEnvoyServer(native?: NativeBuild): Promise<void> {
  try {
    await serveCodex(native)
  } finally {
    await beginStop()
  }
}

async function serveCodex(native: NativeBuild | undefined): Promise<void> {
  const codexPid = process.ppid
  const stopping = new AbortController()
  onStop(() => stopping.abort())
  const stopped = (): boolean => stopping.signal.aborted
  const sharedness = observe(sharedAppServerLater(codexPid), stopped)
  const codexStarted = processStartedLater(codexPid)
  const observedCodexStart = observe(codexStarted, stopped)
  let legacy: CodexThreadRuntime | undefined
  let isOwner = false
  const callServed = async (
    thread: string | undefined,
    name: string,
    args: unknown,
  ): Promise<unknown> => {
    if (legacy === undefined) throw new Error(`Envoy is not ready: ${NOT_STARTED_NOTE}`)
    return await legacy.call(name, args, thread)
  }
  const serverStderr = gatedStderr(() => stopping.signal.aborted)
  const warn = (text: string): void => serverStderr(`envoy-channel: ${text}\n`)
  const options = { ...(await codexRuntimeOptions(process.cwd(), codexPid, warn)), native }
  const { build, configFile, stateDirectory } = options
  keepInstall(build, warn)
  const recordFile = codexSessionRecordFile(stateDirectory, codexPid)
  const serversDirectory = codexServersDirectory(stateDirectory, codexPid)
  let self: CodexServerEntry | undefined
  let recheck: ReturnType<typeof setInterval> | undefined
  let closeTools: (() => Promise<void>) | undefined
  const endedNow = (sessionId: string): Promise<boolean> =>
    sessionEnded(codexEndedFile(stateDirectory, codexPid, sessionId))
  const within = async <T>(
    fact: Observed<T>,
    signal?: AbortSignal,
    by?: number,
  ): Promise<T | undefined> => {
    if (fact.known !== undefined) return fact.known.value
    const ended =
      signal === undefined ? stopping.signal : AbortSignal.any([stopping.signal, signal])
    if (ended.aborted) return undefined
    const { promise, resolve } = Promise.withResolvers<T | undefined>()
    const stop = (): void => resolve(undefined)
    fact.waiters.add(resolve)
    ended.addEventListener("abort", stop, { once: true })
    const id = by === undefined ? undefined : setTimeout(stop, Math.max(0, by - performance.now()))
    try {
      return await promise
    } finally {
      clearTimeout(id)
      fact.waiters.delete(resolve)
      ended.removeEventListener("abort", stop)
    }
  }

  const server = new Server(MCP_SERVER_INFO, {
    capabilities: { tools: {} },
    instructions: CODEX_INSTRUCTIONS,
  })
  const tools = [...channelToolDefinitions().map(codexEnvoyTool), dispatchToolDefinition()]
  server.setRequestHandler(ListToolsRequestSchema, async () => ({ tools }))
  server.setRequestHandler(CallToolRequestSchema, async (request, { signal }) => {
    const thread = callingThread(request.params._meta)
    if (request.params.name === "dispatch") {
      const answer = await runDispatchTool(toolContext, request.params.arguments, thread, signal)
      return {
        content: [{ text: answer.text, type: "text" as const }],
        ...(answer.isError ? { isError: true } : {}),
      }
    }
    const { name, arguments: args } = request.params
    const refusal = followRefusal(name, { stopping: stopped() })
    if (refusal !== undefined) throw new Error(refusal)
    if (options.podRefusal !== undefined) {
      throw new Error(
        `Envoy is off in this Codex: ${options.podRefusal}; its dispatch tool still works`,
      )
    }
    if ((await within(sharedness, signal)) || !isOwner) {
      return mcpResult(
        await callSharedCodexTool(
          serversDirectory,
          sharedToolCall(thread, name, args),
          AbortSignal.any([stopping.signal, signal]),
        ),
      )
    }
    return mcpResult(await callServed(thread, name, args))
  })

  const toolContext: DispatchToolContext = {
    build,
    codexPid,
    configFile,
    observedCodexStart,
    recordFile,
    sharedness,
    stateDirectory,
    within,
  }

  const stop = (): void => void beginStop()
  process.stdin.once("end", stop)

  try {
    await server.connect(new StdioServerTransport())
    if (options.podRefusal !== undefined) {
      warn(options.podRefusal)
      if (!stopped()) {
        const { promise, resolve } = Promise.withResolvers<void>()
        stopping.signal.addEventListener("abort", () => resolve(), { once: true })
        await promise
      }
      return
    }
    const owning = await waitForOwnership(
      serversDirectory,
      process.pid,
      (await within(observe(processStartedLater(process.pid), stopped))) ?? null,
      stopping.signal,
      (entry) => {
        self = entry
      },
      undefined,
      undefined,
      warn,
    )
    if (owning === undefined) return
    isOwner = true
    const owned = owning
    recheck = setInterval(() => {
      void stillOwner(serversDirectory, owned).then(
        (still) => {
          if (!still)
            warn(
              `another plugin server of codex process ${codexPid} owns its Envoy session as well`,
            )
        },
        () => undefined,
      )
    }, OWNER_RECHECK_MS)
    recheck.unref?.()
    const shared = await within(sharedness)
    if (shared === undefined) return
    if (shared) {
      await runSharedCodexOwner(serversDirectory, owning, options, stopping.signal)
    } else {
      closeTools = await serveSharedCodexTools(serversDirectory, owning, ({ thread, name, args }) =>
        callServed(thread, name, args),
      ).catch((error: unknown) => {
        warn(
          `the Envoy tools of this codex process's other threads do not work: ${messageFor(error)}`,
        )
        return undefined
      })
      while (!stopped()) {
        const record = await waitForRecord(
          recordFile,
          codexStarted,
          stopping.signal,
          endedNow,
          options.recordRefused,
        )
        if (record === undefined) return
        const runtime = startCodexThreadRuntime(record, options, {
          recordFile,
          endedNow,
          started: codexStarted,
        })
        legacy = runtime
        const abort = (): void => runtime.stop()
        stopping.signal.addEventListener("abort", abort, { once: true })
        if (stopped()) abort()
        await runtime.done
        stopping.signal.removeEventListener("abort", abort)
      }
    }
  } finally {
    void beginStop()
    clearInterval(recheck)
    process.stdin.off("end", stop)
    await closeTools?.().catch(() => undefined)
    if (self !== undefined) await unregisterServer(serversDirectory, self).catch(() => undefined)
    await server.close().catch(() => undefined)
  }
}

async function runDispatchTool(
  context: DispatchToolContext,
  raw: unknown,
  thread: string | undefined,
  signal: AbortSignal,
): Promise<{ readonly text: string; readonly isError?: boolean }> {
  const {
    build,
    codexPid,
    configFile,
    observedCodexStart,
    recordFile,
    sharedness,
    stateDirectory,
    within,
  } = context
  const parsed = DispatchToolArguments.safeParse(raw)
  if (!parsed.success)
    return {
      isError: true,
      text: `dispatch: the tool takes args (a list of strings) and an optional stdin\n[exit 2]`,
    }
  const refusal = dispatchToolRefusal(parsed.data.args)
  if (refusal !== undefined) return { isError: true, text: `${refusal}\n[exit 2]` }
  if (thread === undefined) {
    return {
      isError: true,
      text: "dispatch: this call names no Codex thread in _meta.threadId, so the dispatch tool ran nothing: it acts only as the thread Codex names there, never as a session a record or an argument names\n[exit 2]",
    }
  }
  const factsBy = performance.now() + DISPATCH_TOOL_TIMEOUT_MS
  const shared = (await within(sharedness, signal, factsBy)) ?? true
  const read = shared
    ? await readCodexSessionRecord(sharedCodexRecordFile(stateDirectory, codexPid, thread))
    : await readCodexSessionRecord(recordFile)
  const current =
    read !== undefined && recordOfProcess(read, await within(observedCodexStart, signal, factsBy))
      ? read
      : undefined
  if (signal.aborted) {
    return {
      isError: true,
      text: "dispatch: the call was cancelled before its command ran\n[exit 2]",
    }
  }
  const sessionId = thread
  const own = current?.session_id === sessionId ? current : undefined
  const home = own?.codex_home ?? codexHome(process.env)
  const { env, isPinned } = await ownDispatchCommand(configFile, {
    baseEnv: process.env,
    home,
    sessionId,
    pluginDirectory: build.directory,
  })
  const turnCwd = isPinned
    ? ((await latestTurnCwd(
        await findTranscript(home, sessionId, own?.transcript_path).catch(
          () => own?.transcript_path ?? null,
        ),
      )) ??
      own?.cwd ??
      current?.cwd ??
      homedir())
    : build.directory
  const { code, output } = await runDispatchCommand(
    join(build.directory, "dist", "dispatch.js"),
    parsed.data.args,
    parsed.data.stdin ?? "",
    { cwd: turnCwd, env },
  )
  return { text: `${output}${output.endsWith("\n") || output === "" ? "" : "\n"}[exit ${code}]` }
}

interface DispatchToolContext {
  readonly build: CodexBuild
  readonly codexPid: number
  readonly configFile: SessionConfigFile
  readonly observedCodexStart: Observed<string | undefined>
  readonly recordFile: string
  readonly sharedness: Observed<boolean>
  readonly stateDirectory: string
  readonly within: <T>(
    fact: Observed<T>,
    signal?: AbortSignal,
    by?: number,
  ) => Promise<T | undefined>
}

export async function runCodexEnvoyStandby(
  codexPid: number,
  appServerStart: string,
  fromHook: boolean,
  native?: NativeBuild,
): Promise<void> {
  try {
    await standBy(codexPid, appServerStart, fromHook, native)
  } finally {
    await beginStop()
  }
}

async function standBy(
  codexPid: number,
  appServerStart: string,
  fromHook: boolean,
  native: NativeBuild | undefined,
): Promise<void> {
  if (!Number.isSafeInteger(codexPid) || codexPid <= 1) return

  const warn = (text: string): void => void process.stderr.write(`envoy-channel: ${text}\n`)
  const installRoot = codexStandbyInstallRoot(process.env) ?? process.cwd()
  const options = { ...(await codexRuntimeOptions(installRoot, codexPid, warn)), native }
  if (options.podRefusal !== undefined) return
  const { stateDirectory } = options
  const serversDirectory = codexServersDirectory(stateDirectory, codexPid)
  const stopping = new AbortController()
  onStop(() => stopping.abort())
  const stop = (): void => void beginStop()
  let entry: CodexServerEntry | undefined
  let lifetime: ReturnType<typeof setInterval> | undefined
  let leftToOwner = false
  try {
    if (!appServerRuns(codexPid, appServerStart)) return
    if (fromHook) {
      await delay(RECORD_POLL_MS)
      if (stopping.signal.aborted) return
      if ((await acceptingCodexOwner(serversDirectory)) !== undefined) {
        leftToOwner = true
        return
      }
      if (!appServerRuns(codexPid, appServerStart)) return
    }
    if (stopping.signal.aborted) return
    let waiting = true
    let checking = false
    let emptySince: number | undefined
    const checkLifetime = async (): Promise<void> => {
      if (!appServerRuns(codexPid, appServerStart)) {
        stop()
        return
      }
      if (!waiting || checking || stopping.signal.aborted) return
      checking = true
      try {
        if (fromHook) {
          const owner = await acceptingCodexOwner(serversDirectory)
          if (waiting && owner !== undefined && owner.pid !== process.pid) {
            stop()
            return
          }
        }
        const state = await readSharedCodexState(stateDirectory, codexPid, appServerStart)
        if (!waiting) return
        if (state.live.size > 0) emptySince = undefined
        else {
          emptySince ??= performance.now()
          if (
            state.endedRegistrations.length === 0 ||
            performance.now() - emptySince >= STANDBY_EMPTY_GRACE_MS
          )
            stop()
        }
      } catch {
      } finally {
        checking = false
      }
    }
    lifetime = setInterval(() => void checkLifetime(), STANDBY_LIFETIME_POLL_MS)
    const owner = await waitForOwnership(
      serversDirectory,
      process.pid,
      processStarted(process.pid) ?? null,
      stopping.signal,
      (published) => {
        entry = published
      },
      undefined,
      undefined,
      undefined,
      true,
    )
    if (owner === undefined || stopping.signal.aborted) return
    waiting = false
    await runSharedCodexOwner(serversDirectory, owner, options, stopping.signal, appServerStart)
  } finally {
    void beginStop()
    clearInterval(lifetime)
    if (entry !== undefined) await unregisterServer(serversDirectory, entry).catch(() => undefined)
    if (!leftToOwner) await deregisterAfterAppServerExit(options, appServerStart)
  }
}

function appServerRuns(codexPid: number, started: string): boolean {
  return processStarted(codexPid) === started && sharedAppServer(codexPid) === true
}

async function deregisterAfterAppServerExit(
  options: CodexRuntimeOptions,
  appServerStart: string,
): Promise<void> {
  const { stateDirectory, codexPid, warn } = options
  const appServer = sharedAppServerExit(codexPid, appServerStart)
  if (appServer === "unknown")
    warn(
      `could not read whether Codex app server ${codexPid} exited; its threads' registrations stay`,
    )
  if (appServer !== "exited") return
  const state = await readSharedCodexState(stateDirectory, codexPid, appServerStart).catch(
    (error: unknown) => {
      warn(`could not read Codex thread records: ${messageFor(error)}`)
      return undefined
    },
  )
  if (state !== undefined)
    await cleanEndedSharedRegistrations(
      [...state.liveRegistrations, ...state.endedRegistrations],
      options,
      new ThreadStartBackoff(),
    )
}

interface CodexRuntimeOptions {
  readonly adds: CodexAdds
  readonly build: CodexBuild
  readonly stateDirectory: string
  readonly codexPid: number
  readonly configFile: ReturnType<typeof sessionConfigFile>
  readonly podSession?: string | undefined
  readonly podRefusal?: string | undefined
  readonly native?: NativeBuild | undefined
  readonly warn: (text: string) => void
  readonly recordRefused: (reason: string) => void
}

interface CodexThreadRuntime {
  readonly done: Promise<void>
  readonly stop: (retainRegistration?: () => Promise<boolean>) => void
  readonly call: (tool: string, args: unknown, thread?: string) => Promise<unknown>
}

async function runSharedCodexOwner(
  serversDirectory: string,
  owner: CodexServerEntry,
  options: CodexRuntimeOptions,
  signal: AbortSignal,
  standbyFor?: string,
): Promise<void> {
  const { stateDirectory, codexPid, podSession, warn, recordRefused } = options
  const started = processStarted(codexPid)
  if (started === undefined || (standbyFor !== undefined && started !== standbyFor)) {
    warn(`the start of codex process ${codexPid} cannot be read; its threads cannot register`)
    return
  }
  const threads = new Map<string, { generation: string; runtime: CodexThreadRuntime }>()
  const closeTools = await serveSharedCodexTools(
    serversDirectory,
    owner,
    async ({ thread, name, args }) => {
      const slot = threads.get(thread)
      if (slot !== undefined) return slot.runtime.call(name, args)
      throw new Error("Envoy is not ready: the calling Codex thread has no active session")
    },
  )
  const standbyBackoff = new ThreadStartBackoff()
  let standby: { child: ChildProcess; published: boolean } | undefined
  let creatingStandby: Promise<void> | undefined
  let idleExit = false
  const provisionStandby = async (shutdown = false): Promise<void> => {
    if (shutdown && creatingStandby !== undefined) {
      await creatingStandby.catch(() => {})
    }
    if ((standbyFor !== undefined && !idleExit) || standby?.published === true) return
    creatingStandby ??= (async () => {
      if (await hasSeparateStandby(serversDirectory, owner)) {
        standbyBackoff.ended(serversDirectory)
        if (standby !== undefined) standby.published = true
        return
      }
      if (standby !== undefined || (!shutdown && !standbyBackoff.mayStart(serversDirectory))) return
      if (processStarted(codexPid) !== started) return
      const failed = (text: string): void => {
        const wait = standbyBackoff.failed(serversDirectory, started, performance.now())
        warn(`${text}; trying again in ${Math.round(wait / 1000)} s`)
      }
      const log = codexStandbyLogFile(serversDirectory)
      let child: ChildProcess
      try {
        const { build } = options
        child = spawnCodexEnvoyStandby(
          build.runningBundle,
          codexPid,
          started,
          log,
          build.directory === build.installRoot
            ? undefined
            : { installRoot: build.installRoot, kind: "copy", stateDirectory },
        )
      } catch (error) {
        failed(`could not start the Codex Envoy standby: ${messageFor(error)}`)
        return
      }
      const attempt = { child, published: false }
      standby = attempt
      let finished = false
      const finish = (text: string, abnormal: boolean): void => {
        if (finished) return
        finished = true
        if (standby === attempt) standby = undefined
        if (!attempt.published) failed(text)
        else if (abnormal) warn(text)
      }
      child.once("error", (error) => {
        finish(`could not start the Codex Envoy standby: ${messageFor(error)}`, true)
      })
      child.once("exit", (code, signal) => {
        finish(
          `the Codex Envoy standby exited ${signal ?? code}; its log is ${log}`,
          code !== 0 && signal === null,
        )
      })
    })().finally(() => {
      creatingStandby = undefined
    })
    return creatingStandby
  }
  let shutdownStandby: Promise<boolean> | undefined
  const findShutdownStandby = async (): Promise<boolean> => {
    await markCodexServerStopping(serversDirectory, owner)
    if ((!signal.aborted && !idleExit) || !appServerRuns(codexPid, started)) return false
    if (standbyFor !== undefined && !idleExit)
      return await hasStandbyServer(serversDirectory, owner)
    if (await hasSeparateStandby(serversDirectory, owner)) return true

    const { live } = await readSharedCodexState(stateDirectory, codexPid, started)
    if (live.size === 0) return false
    const deadline = Date.now() + SHUTDOWN_STANDBY_START_MS
    await provisionStandby(true)
    while (Date.now() < deadline) {
      if (await hasSeparateStandby(serversDirectory, owner)) {
        standbyBackoff.ended(serversDirectory)
        if (standby !== undefined) standby.published = true
        return true
      }
      if (standby === undefined || !appServerRuns(codexPid, started)) return false
      const current = await readSharedCodexState(stateDirectory, codexPid, started)
      if (current.live.size === 0) return false
      await delay(Math.min(RECORD_POLL_MS, Math.max(0, deadline - Date.now())))
    }
    process.stderr.write(
      `envoy-channel: the Codex Envoy standby did not publish an ownership entry before the shutdown startup deadline (${SHUTDOWN_STANDBY_START_MS} ms)\n`,
    )
    return appServerRuns(codexPid, started) && (await hasStandbyServer(serversDirectory, owner))
  }
  const stopThreads = (): void => {
    shutdownStandby ??= findShutdownStandby().catch((error: unknown) => {
      warn(`could not prepare the Codex Envoy standby during shutdown: ${messageFor(error)}`)
      return false
    })
    for (const [thread, { generation, runtime }] of threads) {
      runtime.stop(async () => {
        const file = sharedCodexRecordFile(stateDirectory, codexPid, thread)
        if (
          processStarted(codexPid) !== started ||
          !(await sharedCodexRecordActive(file, generation))
        )
          return false
        return (
          (await shutdownStandby) === true &&
          processStarted(codexPid) === started &&
          (await sharedCodexRecordActive(file, generation))
        )
      })
    }
  }
  const backoff = new ThreadStartBackoff()
  let cleanupBackoff: ThreadStartBackoff | undefined
  let cleanup: Promise<void> | undefined
  signal.addEventListener("abort", stopThreads, { once: true })
  try {
    while (!signal.aborted) {
      const state = await readSharedCodexState(stateDirectory, codexPid, started, (file) =>
        readCodexSessionRecord(file, recordRefused),
      ).catch((error: unknown) => {
        warn(`could not read Codex thread records: ${messageFor(error)}`)
        return undefined
      })
      if (signal.aborted) break
      if (state !== undefined) {
        for (const [thread, slot] of threads) {
          if (state.live.get(thread)?.generation !== slot.generation) slot.runtime.stop()
        }
        backoff.forgetChanged(state.live)
        const ready = state.live
          .entries()
          .filter(([thread]) => !threads.has(thread) && backoff.mayStart(thread))
        const preferred = state.liveRegistrations[0]?.record.session_id
        const candidates =
          podSession === undefined
            ? ready
            : threads.size !== 0
              ? []
              : ready.filter(([thread]) => preferred === undefined || thread === preferred).take(1)
        for (const [thread, record] of candidates) {
          const startedAt = performance.now()
          const runtime = startCodexThreadRuntime(record, options)
          const slot = { generation: record.generation, runtime }
          threads.set(thread, slot)
          void runtime.done
            .then(
              () => backoff.ended(thread),
              (error: unknown) => {
                const wait = backoff.failed(thread, record.generation, startedAt)
                warn(
                  `Codex thread ${thread}: ${messageFor(error)}; trying again in ${Math.round(wait / 1000)} s`,
                )
              },
            )
            .finally(() => threads.delete(thread))
        }
        if (standbyFor === undefined && state.live.size > 0) {
          void provisionStandby().catch((error: unknown) => {
            warn(`could not prepare the Codex Envoy standby: ${messageFor(error)}`)
          })
        }
        if (cleanup === undefined) {
          const ended = state.endedRegistrations.filter(
            ({ record }) => !threads.has(record.session_id),
          )
          if (ended.length > 0) {
            cleanupBackoff ??= new ThreadStartBackoff()
            cleanup = cleanEndedSharedRegistrations(ended, options, cleanupBackoff).finally(() => {
              cleanup = undefined
            })
          } else {
            cleanupBackoff = undefined
          }
        }
        const collect = (candidates = state) =>
          reclaimEndedSharedCodexRecords(stateDirectory, codexPid, started, candidates, {
            owns: async () => {
              if (signal.aborted || processStarted(codexPid) !== started) return false
              const elected = await currentOwner(serversDirectory)
              return (
                elected?.seq === owner.seq &&
                elected.pid === owner.pid &&
                elected.started === owner.started
              )
            },
            hasRuntime: (thread) => threads.has(thread),
            signal,
          })
        await collect().catch((error: unknown) => {
          if (!signal.aborted) warn(`could not collect ended Codex records: ${messageFor(error)}`)
        })
        if (standbyFor !== undefined && state.live.size === 0 && threads.size === 0) {
          idleExit = true
          await cleanup
          await readSharedCodexState(stateDirectory, codexPid, started)
            .then(collect)
            .catch((error: unknown) => {
              if (!signal.aborted)
                warn(`could not collect ended Codex records: ${messageFor(error)}`)
            })
          return
        }
      }
      await delay(RECORD_POLL_MS, undefined, { signal }).catch((error: unknown) => {
        if (!signal.aborted) throw error
      })
    }
  } finally {
    signal.removeEventListener("abort", stopThreads)
    stopThreads()
    await Promise.allSettled([
      closeTools(),
      cleanup,
      shutdownStandby,
      ...[...threads.values()].map(({ runtime }) => runtime.done),
    ])
  }
}

export async function cleanEndedSharedRegistrations(
  registrations: SharedCodexState["endedRegistrations"],
  { configFile, podSession, warn }: Pick<CodexRuntimeOptions, "configFile" | "podSession" | "warn">,
  backoff: ThreadStartBackoff,
): Promise<void> {
  backoff.forgetChanged(
    new Map(
      registrations.map(({ file, clientInstanceID }) => [file, { generation: clientInstanceID }]),
    ),
  )
  await Promise.all(
    registrations.map(async ({ record, clientInstanceID, file }) => {
      if (!backoff.mayStart(file)) return
      const startedAt = performance.now()
      try {
        if (await wasSharedCodexNative(file)) {
          await rm(file, { force: true })
          backoff.ended(file)
          return
        }
        const sessionID = podSession ?? record.session_id
        const { envoy } = await sessionSettings(configFile, process.env, {
          cwd: record.cwd,
          session: sessionID,
        })
        if (!envoy.enabled) return
        const client = createEnvoyClient({
          baseUrl: envoy.url,
          credential: envoy.credential,
          fetch,
        })
        await client.unregisterSession({
          sessionID,
          clientInstanceID,
          timeoutMs: 1_000,
        })
        await rm(file, { force: true })
        backoff.ended(file)
      } catch (error) {
        backoff.failed(file, clientInstanceID, startedAt)
        warn(`could not deregister ended Codex thread ${record.session_id}: ${messageFor(error)}`)
      }
    }),
  )
}

function startCodexThreadRuntime(
  bound: CodexSessionRecord,
  {
    adds,
    stateDirectory,
    codexPid,
    configFile,
    build,
    podSession,
    native: nativeBuild,
    warn,
    recordRefused,
  }: CodexRuntimeOptions,
  legacy?: {
    recordFile: string
    endedNow: (thread: string) => Promise<boolean>
    started: Promise<string | undefined>
  },
): CodexThreadRuntime {
  let record = bound
  let runtime: ChannelToolRuntime | undefined
  let notReady = "the calling Codex thread is starting"
  let session: ChannelSession | undefined
  let connection: ChannelConnection | undefined
  let stream: CodexAgentStream | undefined
  let stopNatsKeeper: () => void = () => undefined
  let stopWatchingRecord: () => void = () => undefined
  let follower: TranscriptFollower | undefined
  let delivery: ReturnType<typeof createCodexDelivery> | undefined
  const recordStores = new Map<string, CodexHostRecords>()
  let leftRecords: CodexLeftRecords | undefined
  const newSourceReads = () =>
    codexSourceReads(podSession === undefined ? SOURCE_MAX_MS : Infinity, warn)
  const stopping = new AbortController()
  const stopped = Promise.withResolvers<void>()
  let retainRegistration: (() => Promise<boolean>) | undefined
  const stop = (retain?: () => Promise<boolean>): void => {
    if (stopping.signal.aborted) return
    retainRegistration = retain
    stopping.abort()
    delivery?.sessionEnded()
    stopped.resolve()
  }
  const generation = bound.generation
  const requireActive = async (): Promise<void> => {
    stopping.signal.throwIfAborted()
    if (generation === undefined) return
    const file = sharedCodexRecordFile(stateDirectory, codexPid, bound.session_id)
    if (!(await sharedCodexRecordActive(file, generation))) {
      stop()
      throw new Error("the calling Codex thread has ended")
    }
    stopping.signal.throwIfAborted()
  }

  const commandScope = createCommandScope()

  const run = async (): Promise<void> => {
    const marker = process.env["LEGION_CODEX_THREAD_FILE"]
    const inbox = codexInboxDirectory(stateDirectory, bound.session_id)
    const sessionOf = (thread: string): string => podSession ?? thread
    const boundSession = sessionOf(bound.session_id)
    if (marker === undefined) await discardWaiting(inbox)
    let recordEnded = false
    let attachRole: (() => Promise<void>) | undefined
    let ready = false
    let moveTo: (next: CodexSessionRecord) => void = () => undefined
    if (legacy !== undefined)
      stopWatchingRecord = watchRecord(
        legacy.recordFile,
        legacy.started,
        legacy.endedNow,
        (next, ended) => {
          const isMoved = next.session_id !== record.session_id
          if (isMoved && podSession === undefined) {
            record = next
            recordEnded = ended
            if (ready) moveTo(next)
            return
          }
          if (isMoved && !ended) {
            stop(async () => true)
            return
          }
          if (ended !== recordEnded) {
            recordEnded = ended
            if (ended) delivery?.sessionEnded()
            else {
              void delivery?.sessionResumed().catch((error: unknown) => warn(messageFor(error)))
              void attachRole?.()
            }
          }
        },
        RECORD_POLL_MS,
        recordRefused,
      )
    const id = new SessionIdentity(boundSession, bound.cwd)
    const receiptWaitMs =
      process.env["LEGION_CODEX_THREAD_FILE"] !== undefined &&
      process.env["LEGION_CODEX_PANE_RECEIPT"] === undefined
        ? 100_000
        : 30_000
    const namesPath = marker === undefined
    const { dispatch, envoy, notice } = await sessionSettings(configFile, process.env, {
      cwd: bound.cwd,
      session: () => id.id,
      codexPaneWait: AbortSignal.any([stopping.signal, AbortSignal.timeout(receiptWaitMs)]),
      relayAlone: namesPath
        ? relayAlone({
            tell(text) {
              notReady = text
              const item = { content: envoyNoticeText({ notice: text }), status: true } as const
              const thread = podSession === undefined ? id.id : undefined
              codexDelivery.deliver(item, undefined, thread).catch((error: unknown) => {
                warn(`the session was not told — ${messageFor(error)}`)
              })
            },
            async wasNative() {
              const own = await left.of(id.id)
              const read = await own?.records.read(own.binding)
              return read?.kind === "found" && wasNative(read.value)
            },
            onPath: tellsPathLoss({
              async record() {
                await recordsOpen.promise
                const binding = { sessionId: id.id, journalId: id.id }
                const records = recordStores.get(id.id)
                return records && { binding, records }
              },
              async show(text) {
                const item = { content: envoyNoticeText({ notice: text }), status: true } as const
                const thread = podSession === undefined ? id.id : undefined
                await codexDelivery.deliver(item, undefined, thread)
                return true
              },
              failed: (error) => warn(`a loss of messages was not told — ${messageFor(error)}`),
            }),
            waits: true,
          })
        : undefined,
    })
    if (notice !== null) warn(notice)
    const title = await sessionTitle(
      legacy === undefined
        ? {}
        : {
            ENVOY_SESSION_TITLE: process.env["ENVOY_SESSION_TITLE"],
            TMUX: process.env["TMUX"],
            TMUX_PANE: process.env["TMUX_PANE"],
          },
      bound.cwd,
    )
    const stampTitle = (sessionId: string, value: string): void => {
      writeSessionTitle(dispatchSessionDirectory(process.env, sessionId), value)
    }
    if (!envoy.enabled) {
      notReady = `Envoy is off for this session: ${envoy.error ?? envoy.notice}`
      if (dispatch.enabled) stampTitle(id.id, title(id.id))
      await stopped.promise
      return
    }

    const sessionsBefore = codexSessionsBefore(stateDirectory)
    const command = (): CodexCommand => ({
      codexHome: record.codex_home,
      env: codexProcessEnv(codexPid, process.env),
      executable: record.codex_executable ?? "codex",
    })
    const client = createEnvoyClient({
      baseUrl: envoy.url,
      credential: envoy.credential,
      noCredential: envoy.noCredential,
      fetch: globalThis.fetch,
      withoutCredential: withoutCredentialOncePerSession(
        (line) => {
          warn(`dispatch: ${line}`)
        },
        () => id.id,
      ),
      stopping: () => stopping.signal.aborted,
    })
    const clientInstanceID = newClientInstanceID()
    const runningSession = (): string => record.session_id
    const stores = new Map<string, CodexHostRecords>()
    const leftSessions = new Set<string>()
    const nativeSessions = new Set<string>()
    const hadRecords = new Map<string, boolean>()
    let storeSteps: Parameters<OpenHostRecords>[0]["steps"] | undefined
    const recordsOpen = Promise.withResolvers<void>()
    let recordRuntime: ClaudeRecordRuntime | undefined
    const openRecords: OpenHostRecords = async ({ binding, listenerTopics, steps }) => {
      storeSteps ??= steps
      const named = (): CodexSessionRecord | undefined =>
        [record, bound].find(({ session_id }) => sessionOf(session_id) === binding.sessionId)
      const target = named()
      if (target === undefined) {
        return { kind: "unavailable", reason: "Codex has not named this session's rollout yet" }
      }
      const { sessionId } = binding
      const isKnown = hadRecords.get(sessionId) ?? hasCodexHostRecords(stateDirectory, sessionId)
      hadRecords.set(sessionId, isKnown)
      const store =
        recordStores.get(binding.sessionId) ??
        createCodexHostRecords({
          binding,
          thread: target.session_id,
          codexHome: target.codex_home,
          stateDirectory,
          transcriptPath: () => named()?.transcript_path ?? null,
          steps,
          sourceReads: newSourceReads(),
        })
      recordStores.set(binding.sessionId, store)
      const opened = await takeOverCodexRecords({
        binding,
        records: store,
        stateDirectory,
        listenerTopics,
      })
      if (opened.kind !== "found") return opened
      const history = await store.listLegacyRows()
      if (history.kind === "unavailable") return history
      stores.set(binding.sessionId, store)
      if (binding.sessionId === boundSession) recordsOpen.resolve()
      const hasShownNothing = history.kind === "absent" || history.value.length === 0
      const isFirst =
        !isKnown &&
        hasShownNothing &&
        podSession === undefined &&
        target.source === "startup" &&
        transcriptSources(sessionId).kind === "none"
      const records = {
        ...store,
        isFirstStart: async () => ({ kind: "found", value: isFirst }) as const,
      }
      return { kind: "found", value: { records, view: opened.value } }
    }
    const storeOf = (sessionId: string): CodexHostRecords => {
      const store = stores.get(sessionId)
      if (store !== undefined) return store
      if (storeSteps === undefined || !leftSessions.has(sessionId)) {
        throw new Error("this Codex session's records are not open")
      }
      const left =
        recordStores.get(sessionId) ??
        createCodexHostRecords({
          binding: { sessionId, journalId: sessionId },
          thread: sessionId,
          codexHome: record.codex_home,
          stateDirectory,
          steps: storeSteps,
          sourceReads: newSourceReads(),
        })
      recordStores.set(sessionId, left)
      stores.set(sessionId, left)
      return left
    }
    const outages = new Map<string, RecordsOutage>()
    const outageOf = (thread: string): RecordsOutage => {
      const known = outages.get(thread)
      if (known !== undefined) return known
      const outage = recordsOutage({
        show: (text, isOver, began) => {
          const line = { of: "places", session: sessionOf(thread), outage: began, isOver } as const
          const item = { content: text, status: true, line } as const
          codexDelivery.deliver(item, undefined, thread).catch((error: unknown) => {
            warn(`the session could not be told whether its messages wait — ${messageFor(error)}`)
          })
        },
        stopping: () => stopping.signal.aborted,
      })
      outages.set(thread, outage)
      return outage
    }
    const standing = (left: string): SessionStanding => ({
      isPod: podSession !== undefined,
      role: nativeSessions.has(left) ? "none" : (session?.role() ?? "not known"),
    })
    const takes = codexTakes({
      stateDirectory,
      adds,
      command,
      warn,
      sessionOf,
      of: storeOf,
      before: {
        ...sessionsBefore,
        async of(sessionId) {
          const before = await sessionsBefore.of(sessionId)
          for (const each of before) leftSessions.add(each.sessionId)
          return before
        },
      },
      handoffs: async (identity) => {
        if (phaseRole === undefined || identity.sessionId !== boundSession) return []
        const kept = await handoffsOf(await phaseRole(), identity)
        return kept.map(({ handoff: { clientId, admission } }) => ({
          clientId,
          thread: bound.session_id,
          admission,
        }))
      },
      hold: (sessionId) =>
        recordRuntime?.binding.sessionId === sessionId ? recordRuntime.hold : undefined,
      process: () => ({
        pid: codexPid,
        started: record.codex_started ?? undefined,
        generation: record.generation,
      }),
      standing,
      outageOf,
      signal: stopping.signal,
    })
    let following: string | undefined
    let followedRollout = bound.transcript_path
    const managedSession =
      marker === undefined ? undefined : (await readCodexThreadMarker(marker)).threadId
    const phaseRole =
      marker !== undefined &&
      managedSession === bound.session_id &&
      bound.codex_home === process.env["CODEX_HOME"]
        ? () =>
            codexRelayPhaseSource(
              bound.codex_home,
              bound.session_id,
              marker,
              Number(process.env["LEGION_GENERATION"]),
              stopping.signal,
            )
        : undefined
    const managedItem = async (
      handoff: ManagedCodexHandoff,
      known?: CodexInboxItem["identity"],
    ): Promise<CodexInboxItem> => {
      const attempt = handoff.attempt ?? undefined
      const identity =
        known ??
        (await storeOf(boundSession).acceptedIdentity(
          handoff.messageId,
          handoff.eventId ?? undefined,
          attempt,
        ))
      return {
        content: handoff.content,
        dispatchMessageId: handoff.messageId,
        ...(attempt === undefined ? {} : { dispatchAttempt: attempt }),
        take: { sessionId: boundSession, messageId: handoff.messageId },
        ...(handoff.eventId === null ? {} : { eventId: handoff.eventId }),
        ...(identity === undefined ? {} : { identity }),
      }
    }
    const planHandoff = async (
      handoff: ManagedCodexHandoff,
      inbox: string,
      known?: CodexInboxItem["identity"],
    ) => {
      if (handoff.inbox !== inbox)
        throw new Error("The accepted Codex handoff belongs to another inbox")
      return {
        inbox,
        entry: handoff.entry,
        item: await managedItem(handoff, known),
        stage: handoff.admission === "prepared" && handoff.hostConfirmed === 0,
      }
    }
    const handoffsOf = async (source: PhaseSource, card: HandledIdentity) => {
      const named = await readManagedCodexHandoffsOf(source, {
        messageId: card.person?.id,
        eventId: card.eventId,
      })
      const items = await Promise.all(
        named.map(async (handoff) => ({ handoff, item: await managedItem(handoff) })),
      )
      return items.filter(({ item }) => isKeptHandoffOf(item, card))
    }
    const isServed = (): boolean =>
      record.session_id === managedSession && record.codex_home === bound.codex_home
    const managedHandoffs: ManagedHandoffs | undefined = phaseRole && {
      async prepare({ inbox, entry }, item) {
        if (!isServed()) return undefined
        const handoff = await prepareManagedCodexHandoff(await phaseRole(), inbox, entry, item)
        return await planHandoff(handoff, inbox, item.identity)
      },
      async resume(inbox, card) {
        if (!isServed()) return undefined
        const [kept] = await handoffsOf(await phaseRole(), card)
        return kept && (await planHandoff(kept.handoff, inbox, kept.item.identity))
      },
      async giveAgain({ inbox, entry }) {
        const source = await phaseRole()
        const handoff = await readManagedCodexHandoff(source, inbox, entry)
        if (handoff === null) return undefined
        await retryManagedCodexAdmission(source, handoff.clientId)
        const again = await readManagedCodexHandoff(source, inbox, entry)
        return again === null ? undefined : await planHandoff(again, inbox)
      },
      isPending: async ({ inbox, entry }) =>
        await hasPendingCodexHookTake(await phaseRole(), inbox, entry),
      async isTaken({ inbox, entry }) {
        const source = await phaseRole()
        const handoff = await readManagedCodexHandoff(source, inbox, entry)
        if (handoff === null) return false
        const { clientId } = handoff
        if (await codexRelayDeliveryWasHandled(source.home, source.sessionID, clientId)) return true
        const receipt = await readCodexRelayDelivery(source.home, source.sessionID, clientId)
        if (receipt?.consumed !== true) return false
        await recordManagedCodexNativeTake(source, clientId)
        return true
      },
      async confirm({ inbox, entry }) {
        const source = await phaseRole()
        const { hooks } = await readCodexPhaseNews(source, true)
        const take = hooks.find((hook) => hook.inbox === inbox && hook.entry === entry)
        if (take !== undefined) await confirmCodexHookTake(source, take)
      },
      async putBack({ inbox, entry }) {
        const source = await phaseRole()
        const handoff = await readManagedCodexHandoff(source, inbox, entry)
        if (handoff?.reservation == null) retryHookTake(inbox, entry)
        else await returnCodexHookTake(source, inbox, entry, handoff.reservation)
      },
      async recover(directory) {
        if (!stores.has(boundSession)) return []
        const recovered: { name: string; item: CodexInboxItem }[] = []
        for (const handoff of await readPreparedCodexHandoffs(await phaseRole(), directory)) {
          const { entry } = handoff
          const item = await managedItem(handoff)
          const where = await takes.whereIsEntry({
            inbox: directory,
            entry,
            thread: bound.session_id,
            item,
          })
          if (where.kind === "shown") {
            await managedHandoffs?.confirm({ inbox: directory, entry })
          } else if (where.kind === "nowhere" && handoff.reservation === null) {
            await putInbox(directory, item, entry)
          } else if (where.kind === "with codex" && where.spot === "running add") {
            recovered.push({ name: entry, item })
          }
        }
        return recovered
      },
    }
    if (managedHandoffs !== undefined) {
      await discardWaiting(inbox, (entry) =>
        managedHandoffs.isPending({ inbox, entry }).catch((error: unknown) => {
          warn(`could not read the managed Codex inbox while starting: ${messageFor(error)}`)
          return true
        }),
      )
    }
    const queue = async (
      item: CodexInboxItem,
      deliveryKey?: string,
      handoff?: CodexInboxHandoff,
    ): Promise<void> => {
      const target = record
      if (legacy === undefined) await requireActive()
      const managed =
        phaseRole !== undefined &&
        target.session_id === managedSession &&
        target.codex_home === bound.codex_home
          ? await phaseRole()
          : undefined
      if (deliveryKey !== undefined && managed === undefined) {
        throw new Error(
          "The Codex relay delivery does not belong to the native parent thread and home",
        )
      }
      const registered =
        managed === undefined || handoff === undefined
          ? null
          : await readManagedCodexHandoff(managed, handoff.inbox, handoff.entry)
      if (
        registered !== null &&
        (registered.admission !== "prepared" || registered.hostConfirmed !== 0)
      )
        return
      if (managed !== undefined && handoff !== undefined && registered?.reservation != null) {
        if ((await hookTakeState(handoff.inbox, handoff.entry)) !== "server") {
          throw new Error("The native queue does not own the reserved Codex inbox item")
        }
        await releaseCodexHookTake(managed, handoff.inbox, handoff.entry, registered.reservation)
      }
      const phase =
        managed === undefined ? undefined : await readCodexPhaseNews(managed, handoff !== undefined)
      const pending =
        handoff === undefined
          ? undefined
          : phase?.hooks.find((row) => row.inbox === handoff.inbox && row.entry === handoff.entry)
      const declaration =
        registered !== null
          ? (registered.declaration ?? undefined)
          : pending === undefined
            ? phase?.wait?.sequence
            : (pending.declaration ?? undefined)
      const waitId =
        registered !== null
          ? registered.waitId
          : pending === undefined
            ? phase?.wait?.id
            : pending.waitId
      const prepared =
        managed === undefined || (declaration === undefined && !registered?.hookTargetCaptured)
          ? undefined
          : {
              claimToken: managed.claimToken,
              generation: managed.generation,
              target:
                declaration !== undefined && waitId == null
                  ? { kind: "declaration" as const, sequence: declaration }
                  : { kind: "wait" as const, id: waitId ?? null },
            }
      if (target !== record) {
        throw new Error(
          "the Codex session changed while preparing its queue; the message is sent again",
        )
      }
      await takes.queue(
        target.session_id,
        registered === null
          ? item
          : withRepeatOf(await managedItem(registered, item.identity), item),
        managed === undefined
          ? undefined
          : {
              deliveryKey,
              signal: stopping.signal,
              prepared,
              ...(registered === null
                ? {}
                : {
                    admission: {
                      clientId: registered.clientId,
                      attempt: (requireOpen, place) =>
                        attemptManagedCodexAdmission(
                          managed,
                          registered.clientId,
                          requireOpen,
                          place,
                        ),
                      accept: () => acceptManagedCodexAdmission(managed, registered.clientId),
                      retry: () => retryManagedCodexAdmission(managed, registered.clientId),
                    },
                  }),
            },
      )
      if (managed !== undefined && pending !== undefined && registered === null) {
        await completeCodexHookNews(managed, pending).catch((error: unknown) => {
          warn(
            `could not settle the Codex hook handoff after native queue acceptance: ${messageFor(error)}`,
          )
        })
      }
    }
    const giveToCurrent = async (item: CodexInboxItem, named: HandledIdentity): Promise<void> => {
      for (;;) {
        const sessionId = sessionOf(record.session_id)
        if (sessionId === named.sessionId) {
          throw new StartupDeferral("the Codex session that this message belongs to is back")
        }
        const runtime = recordRuntime
        if (runtime?.binding.sessionId === sessionId && !runtime.isClosed()) {
          try {
            return await giveMovedMessage(runtime, item, { ...named, sessionId }, deliver)
          } catch (error) {
            if (!(error instanceof StartupDeferral) && !runtime.isClosed()) throw error
          }
        }
        await delay(RECORD_POLL_MS, undefined, { signal: stopping.signal })
      }
    }
    const codexDelivery = createCodexDelivery({
      inboxDirectory: (sessionId) => codexInboxDirectory(stateDirectory, sessionId),
      managed: managedHandoffs,
      synchronize: async () => {
        const timer = new AbortController()
        const signal = AbortSignal.any([stopping.signal, timer.signal])
        const read = async (): Promise<() => boolean> => {
          for (;;) {
            signal.throwIfAborted()
            if (following !== record.session_id) {
              moveTo(record)
              continue
            }
            const target = record
            await followNewest(target)
            const current = follower
            const bindingCurrent = (): boolean =>
              current === follower && target === record && following === target.session_id
            await current?.read(signal)
            if (legacy === undefined) await requireActive()
            signal.throwIfAborted()
            if (bindingCurrent()) return bindingCurrent
          }
        }
        try {
          const bindingCurrent = await Promise.race([
            read(),
            delay(TRANSCRIPT_CATCH_UP_MS, undefined, { signal }),
          ])
          if (bindingCurrent === undefined) {
            throw new StartupDeferral("the Codex transcript is still being read")
          }
          return bindingCurrent
        } finally {
          timer.abort()
        }
      },
      queue,
      passOn: (item) => {
        const named = takes.movedFrom(item, record.session_id)
        return named === undefined ? undefined : giveToCurrent(item, named)
      },
      settle: takes.settle,
      entry: takes.entry,
      move: (about) => decideMove(standing(sessionOf(about))),
      sessionId: runningSession,
      warn,
    })
    delivery = codexDelivery
    const deliver = codexDelivery.deliver
    let waitingGap: { thread: string; eventId: string; shown: () => void } | undefined
    const checkGap = async (thread: string): Promise<void> => {
      const gap = waitingGap
      if (gap === undefined || gap.thread !== thread) return
      const inbox = codexInboxDirectory(stateDirectory, thread)
      if ((await gapLineShown(inbox, gap.eventId)) && gap === waitingGap) {
        waitingGap = undefined
        gap.shown()
      }
    }
    if (recordEnded) codexDelivery.sessionEnded()

    const transcriptSources = (session: string, held?: string): TranscriptSources => {
      const ofThread = record.session_id === session ? record.transcript_path : null
      const rollout = held ?? (podSession === undefined ? ofThread : followedRollout)
      return rollout === null
        ? UNKNOWN_TRANSCRIPT_SOURCES
        : statedSources(readKeptSourcesSync(rollout), session)
    }

    const follow = (sessionId: string, path: string, codexHome: string): void => {
      follower?.stop()
      following = sessionId
      followedRollout = path
      follower = followRollout({
        codexHome,
        inboxDirectory: codexInboxDirectory(stateDirectory, sessionId),
        isReminder: (clientId) => isCodexReminder(codexHome, sessionId, clientId),
        onEvent: (event) => {
          if (event.kind === "user" || event.kind === "event") recordRuntime?.rowsChanged()
          if (waitingGap !== undefined) {
            void checkGap(sessionId).catch((error: unknown) => warn(messageFor(error)))
          }
          if (event.kind === "turn-started") codexDelivery.turnStarted()
          else if (event.kind === "turn-ended") {
            void codexDelivery.turnEnded().catch((error: unknown) => warn(messageFor(error)))
          }
        },
        path,
        stream,
        warn,
      })
    }
    const followNewest = async (target: CodexSessionRecord): Promise<void> => {
      const path = await findTranscript(
        target.codex_home,
        target.session_id,
        target.transcript_path,
      )
      const held = await follower?.withFile(async () => true)
      const moved = target !== record || following !== target.session_id || stopping.signal.aborted
      if (moved || path === null || path === followedRollout) return
      const newer = basename(path) > basename(followedRollout)
      if (held === true && !newer) return
      codexDelivery.turnForgotten()
      follow(target.session_id, path, target.codex_home)
    }
    const rolloutScan = setInterval(() => {
      void followNewest(record).catch(() => undefined)
    }, ROLLOUT_SCAN_MS)
    rolloutScan.unref?.()
    stopping.signal.addEventListener("abort", () => clearInterval(rolloutScan), { once: true })

    moveTo = (next) => {
      if (stopping.signal.aborted) return
      outages.get(next.session_id)?.sessionChanged()
      if ("off" in envoy.inbound) id.set(next.session_id)
      stream?.rebind(next.session_id)
      follow(next.session_id, next.transcript_path, next.codex_home)
      void codexDelivery.rebind(recordEnded).catch((error: unknown) => warn(messageFor(error)))
    }

    const useStream = (next: ChannelConnection): void => {
      connection = next
      stream?.useConnection(next)
    }
    const sharedFile = sharedCodexRecordFile(stateDirectory, codexPid, bound.session_id)
    const left = codexLeftRecords({ codexHome: () => record.codex_home, stateDirectory })
    leftRecords = left
    const nativeOptions = (
      path: NativeBuild,
      servers: PathServers,
      name: string,
    ): NativeSessionOptions => {
      const dial = nativeDial({
        name,
        listenerUrl: envoy.url,
        signal: stopping.signal,
        stopping: () => stopping.signal.aborted,
        warn,
        useStream,
      })
      return {
        ...path,
        ...dial,
        servers,
        openSessionMail(opening) {
          nativeSessions.add(opening.session)
          if (generation !== undefined) {
            void noteSharedCodexNative(sharedFile, clientInstanceID).catch((error: unknown) =>
              warn(`could not note that this thread left the listener — ${messageFor(error)}`),
            )
          }
          return path.openSessionMail(opening)
        },
        async dialRelay(served, given) {
          if (generation !== undefined) {
            await recordSharedCodexRegistration(sharedFile, generation, clientInstanceID)
          }
          nativeSessions.delete(served)
          return await dial.dialRelay(served, given)
        },
        deliveryModes: () => ({ kind: "known", takes: CODEX_CAPABILITIES }),
        harness: codexMailHarness({
          delivery: codexDelivery,
          takeFromQueue: (identity, cameLate) =>
            takes.takeBack(runningSession(), identity, cameLate),
          mayHaveSeen: (identity) => takes.mayHaveSeen(runningSession(), identity),
          isLost: (identity, signal) => takes.isLost(runningSession(), identity, signal),
        }),
        recordOf: left.of,
        async startsNew(previous, next) {
          if (legacy === undefined || podSession !== undefined) return false
          const served = await readCodexSessionRecord(legacy.recordFile)
          if (served?.session_id !== next) return false
          if (served.source !== "startup" && served.source !== "clear") return false
          const began = await personBeganAt(served.transcript_path)
          const read = await (stores.get(previous) ?? left).latestTurn(previous)
          if (began === undefined || read?.kind !== "found") return false
          const { value: turn } = read
          const isOver =
            turn !== undefined && turn.state !== "running" && turn.at > 0 && turn.at <= began
          if (!isOver) return false
          const isNamed = findTranscript(served.codex_home, previous).then(
            (newest) => newest === null || lastTurnNames(newest, next),
          )
          return !(await isNamed.catch(() => true))
        },
      }
    }

    await requireActive()
    const { inbound } = envoy
    if ("off" in inbound) {
      session = inboundOffChannelSession({
        identity: id,
        stateDirectory,
        why: inbound.off,
        stopping: () => stopping.signal.aborted,
      })
    } else {
      const natsName = channelConnectionName(
        `codex-envoy-channel-${id.id}`,
        build.installedBundle,
        CODEX_PACKAGE_NAME,
      )
      const servers = nativeWayServers(inbound)
      const native =
        nativeBuild !== undefined && marker === undefined && servers !== undefined
          ? nativeOptions(nativeBuild, servers, natsName)
          : undefined
      const dialled: ChannelInbound =
        native === undefined
          ? await dialChannelInbound(
              inbound,
              envoy.url,
              () => id.id,
              natsName,
              warn,
              connect,
              stopping.signal,
              () => stopping.signal.aborted,
            )
          : { connection: NO_CONNECTION, stop: () => undefined, liveView: true }
      connection = dialled.connection
      stopNatsKeeper = dialled.stop
      notReady = "it registers this session with Envoy"
      await requireActive()
      const admission = dialled.followSession === undefined ? undefined : sessionAdmission(id.id)
      const admitting = admittingMoves(admission, id)
      const followSession = admitting(dialled.followSession)
      const reopen = channelReopener({
        inbound,
        listenerUrl: envoy.url,
        session: () => id.id,
        name: natsName,
        signal: stopping.signal,
        stopping: () => stopping.signal.aborted,
        warn,
        swapKeeper: (stop) => {
          stopNatsKeeper()
          stopNatsKeeper = stop
        },
        admitting,
        useConnection: useStream,
      })
      stream = startCodexAgentStream({
        connection,
        liveView: dialled.liveView,
        sessionId: id.id,
        startedAt: processStartedAt(codexPid, Date.now()),
        warn,
        transcriptSources,
        ...(admission === undefined
          ? {}
          : { admitted: (next: string) => admission.admitted(next) }),
      })
      follow(bound.session_id, bound.transcript_path, bound.codex_home)
      if (generation !== undefined) {
        const published =
          bound.codex_started !== null &&
          (await publishSharedCodexRegistration(
            sharedFile,
            generation,
            bound.codex_started,
            clientInstanceID,
            stopping.signal,
          ))
        if (!published) {
          stop()
          return
        }
        if (native !== undefined) await noteSharedCodexNative(sharedFile, clientInstanceID)
        await requireActive()
      }
      const sessionDispatch = codexSessionDispatch(
        configFile,
        bound.cwd,
        podSession ?? (() => id.id),
        namesPath,
      )
      const notifier = codexCardNotifier((item, key, session) =>
        deliver(
          item,
          marker === undefined ? undefined : key,
          podSession === undefined ? session : undefined,
        ),
      )
      notifier.retentionGap = async (sessionId, eventId, content, shown) => {
        const thread = podSession === undefined ? sessionId : runningSession()
        waitingGap = { thread, eventId, shown }
        await deliver({ eventId, content, status: true, retentionGap: true }, undefined, thread)
        await checkGap(thread)
      }
      const currentThread = (sid: string): boolean =>
        !stopping.signal.aborted &&
        !recordEnded &&
        sessionOf(record.session_id) === sid &&
        (legacy === undefined ||
          !existsSync(codexEndedFile(stateDirectory, codexPid, record.session_id)))
      const codexShell = createCodexShellHostAdapter(
        {
          threadId: () => sessionOf(record.session_id),
          isShuttingDown: () => stopping.signal.aborted,
          isThreadOpen: currentThread,
          isThreadCurrent: currentThread,
          workingDirectory: () => record.cwd,
        },
        notifier,
        () => hostProcessEnv(codexPid),
      )
      const started = await startChannelSession({
        capabilities: () => CODEX_CAPABILITIES,
        client,
        clientInstanceID,
        configFile,
        ...(namesPath ? { namesPath } : {}),
        connection,
        dispatch: sessionDispatch,
        ...(legacy === undefined || podSession !== undefined
          ? {}
          : { handoffPid: codexPid, notesEveryMove: true }),
        heartbeatMs: envoy.heartbeatMs,
        identity: id,
        ...(followSession === undefined ? {} : { followSession }),
        ...(dialled.reportOutagesTo === undefined
          ? {}
          : { reportOutagesTo: dialled.reportOutagesTo }),
        notifier,
        githubWithheldViaNotifier: true,
        pluginVersion: installedPluginVersion(build.installedBundle) ?? "source",
        pluginName: CODEX_PACKAGE_NAME,
        hostRecords: {
          open: openRecords,
          file: (sessionId) => codexHostRecordsFile(stateDirectory, sessionId),
          isLost: (identity, signal) => takes.isLost(runningSession(), identity, signal),
          knowsTakes: true,
          ...(podSession === undefined
            ? { leaves: sessionsBefore.note }
            : { removalLoses: EARLIER_THREADS }),
        },
        router: (_state, reply, _taken, _tell, records) => {
          recordRuntime = records
          return createCodexUserTurnRouter({
            records,
            ask: async (question, sessionId) => {
              if (legacy === undefined) await requireActive()
              const thread = podSession === undefined ? sessionId : runningSession()
              return askSideQuestion(command(), thread, question)
            },
            deliver,
            dispatch: sessionDispatch,
            managedAcceptance:
              phaseRole === undefined
                ? undefined
                : (sessionId) => {
                    if (
                      sessionId !== managedSession ||
                      record.session_id !== sessionId ||
                      record.codex_home !== bound.codex_home
                    )
                      return undefined
                    return {
                      request: async (delivery, create) =>
                        retainManagedCodexAcceptance(
                          await phaseRole(),
                          delivery.id,
                          delivery.attempt,
                          create,
                        ),
                      forget: async (delivery) =>
                        forgetManagedCodexAcceptance(
                          await phaseRole(),
                          delivery.id,
                          delivery.attempt,
                        ),
                      handoff: async (delivery, item) => {
                        await prepareManagedCodexHandoff(
                          await phaseRole(),
                          inbox,
                          inboxItemName(),
                          item,
                          delivery.attempt,
                        )
                      },
                    }
                  },
            reply,
            runningSession: () => sessionOf(runningSession()),
            sessionId: () => id.id,
            warn,
            shellCommand: (command, line, messageId, sessionId) =>
              commandScope.executeCommand(codexShell, sessionId, command, line, {
                messageId,
              }),
          })
        },
        ...(native === undefined ? { reopen } : { native }),
        savesAtStopMs: SAVES_AT_STOP_MS,
        startSignal: stopping.signal,
        stateDirectory,
        title,
        transcriptSources,
        userAgent: CODEX_ENVOY_USER_AGENT,
        ...(dispatch.enabled ? { stampTitle } : {}),
      })
      session = started
      await requireActive()
      attachRole = codexRoleAttachment({
        marker: process.env["LEGION_CODEX_THREAD_FILE"],
        sessionID: () => id.id,
        ended: () => recordEnded,
        client,
        clientInstanceID,
        session: started,
        signal: stopping.signal,
        log: warn,
      })
      void attachRole()
    }
    runtime = { client, clientInstanceID, identity: id, session }
    if (following === undefined) follow(bound.session_id, bound.transcript_path, bound.codex_home)

    ready = true
    if (record.session_id !== following) moveTo(record)
    if (phaseRole !== undefined && !recordEnded) {
      void follower
        ?.read(AbortSignal.any([stopping.signal, AbortSignal.timeout(TRANSCRIPT_CATCH_UP_MS)]))
        .then(() => recordsOpen.promise)
        .then(() => (recordEnded ? undefined : codexDelivery.sessionResumed()))
        .catch((error: unknown) => warn(messageFor(error)))
    }
    await stopped.promise
  }
  const done = run()
    .catch((error: unknown) => {
      if (!stopping.signal.aborted) throw error
    })
    .finally(async () => {
      stop()
      await commandScope.stopAll()
      stopWatchingRecord()
      follower?.stop()
      stream?.stop()
      stopNatsKeeper()
      const settled = await Promise.allSettled([
        delivery?.stop(),
        session?.shutdown(retainRegistration),
      ])
      await settledWithin(
        Promise.all([leftRecords, ...recordStores.values()].map((store) => store?.close())),
        SHUTDOWN_SETTLE_MS,
      )
      if (connection !== undefined) {
        if (session === undefined) await closeUnstartedConnection(connection)
        else await connection.close().catch(() => undefined)
      }
      for (const result of settled) {
        if (result.status === "rejected") throw result.reason
      }
    })
  return {
    done,
    stop,
    async call(tool, args, thread) {
      if (stopping.signal.aborted)
        throw new Error(
          followRefusal(tool, { stopping: true }) ??
            "Envoy is not ready: the calling Codex thread has no active session",
        )
      await requireActive()
      if (thread !== undefined && thread !== record.session_id) {
        throw new Error(`Envoy is not ready: ${OTHER_THREAD_NOTE}`)
      }
      if (runtime === undefined) throw new Error(`Envoy is not ready: ${notReady}`)
      if (runtime.identity.id !== (podSession ?? record.session_id)) {
        throw new Error("Envoy is not ready: the calling Codex thread is starting")
      }
      return executeEnvoyTool(runtime, tool, args)
    },
  }
}

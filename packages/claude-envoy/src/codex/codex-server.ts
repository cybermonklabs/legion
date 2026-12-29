import { type ChildProcess, spawn } from "node:child_process"
import { unwatchFile, watch, watchFile } from "node:fs"
import { mkdir, rm } from "node:fs/promises"
import { homedir } from "node:os"
import { basename, delimiter, dirname, isAbsolute, join, relative, resolve, sep } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { DELIVERY_CAPABILITIES } from "@legion/contracts"
import type { RenderInboundResult } from "@legion/envoy-client/delivery"
import { commandAt, MULTI_WORD_COMMANDS } from "@legion/envoy-client/dispatch-command"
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
  SESSION_VARIABLES,
} from "@legion/envoy-client/dispatch-session-directory"
import { writeSessionTitle } from "@legion/envoy-client/dispatch-session-state"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionDispatchUrl,
  sessionSettings,
} from "@legion/envoy-client/session-settings"
import {
  createEnvoyClient,
  newClientInstanceID,
  withoutCredentialOncePerSession,
} from "@legion/envoy-client/transport"
import { HostAbiDeliveryError, type HostAbiServer, startHostAbiServer } from "@legion/host-abi"
import type { UserTurnAcceptFrame } from "@legion/pi-shared/accept-user-turn"
import type { PersonTurnDisposition, PersonTurnEvent } from "@legion/pi-shared/person-turn-event"
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import {
  CallToolRequestSchema,
  ListToolsRequestSchema,
  type ToolAnnotations,
} from "@modelcontextprotocol/sdk/types.js"
import { connect } from "nats"
import { z } from "zod"
import {
  name as CODEX_PACKAGE_NAME,
  version as CODEX_PACKAGE_VERSION,
} from "../../codex/package.json" with { type: "json" }
import {
  admittingMoves,
  channelReopener,
  closeUnstartedConnection,
  dialChannelInbound,
  sessionAdmission,
} from "../channel-connection"
import type { ChannelConnection } from "../channel-topics"
import { configuredValue, pluginDataDirectory } from "../claude-session"
import {
  type ChannelNotifier,
  type ChannelSession,
  type ChannelToolRuntime,
  channelToolDefinitions,
  executeEnvoyTool,
  MCP_SERVER_INFO,
  mcpResult,
  startChannelSession,
} from "../envoy-channel-server"
import { inboundOffChannelSession } from "../envoy-off"
import { channelConnectionName, installedPluginVersion } from "../installed-build"
import {
  acceptManagedCodexAdmission,
  attemptManagedCodexAdmission,
  completeCodexHookNews,
  forgetManagedCodexAcceptance,
  hasConfirmedCodexHookTake,
  hasPendingCodexHookTake,
  type ManagedCodexHandoff,
  prepareManagedCodexHandoff,
  readCodexPhaseNews,
  readManagedCodexHandoff,
  readManagedCodexHandoffOfEvent,
  readPreparedCodexHandoffs,
  recordManagedCodexNativeTake,
  releaseCodexHookTake,
  retainManagedCodexAcceptance,
  retryManagedCodexAdmission,
} from "../legion/codex-phase-news"
import { attachCodexEnvoyRole, readCodexThreadMarker } from "../legion/codex-role-binding"
import { SessionIdentity } from "../session-identity"
import { sessionTitle } from "../session-title"
import { StartupDeferral } from "../startup-deferral"
import { gatedStderr } from "../stop-gates"
import { type CodexAgentStream, startCodexAgentStream } from "./codex-agent-stream"
import {
  askSideQuestion,
  type CodexCommand,
  codexProcessEnv,
  codexRelayDeliveryWasHandled,
  codexRelayPhaseSource,
  readCodexRelayDelivery,
} from "./codex-cli"
import { type CodexInboxHandoff, createCodexDelivery } from "./codex-delivery"
import { followRollout } from "./codex-history"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  discardWaiting,
  hookTakeState,
  inboxItemName,
  putInbox,
} from "./codex-inbox"
import {
  createLauncherTurnDelivery,
  type LauncherTurnDelivery,
  launcherSocketPath,
} from "./codex-launcher-delivery"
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
import { beginStop, onStop, processStarted, processStartedLater } from "./codex-process-reads"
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
  publishSharedCodexRegistration,
  readCodexSessionRecord,
  readSharedCodexState,
  reclaimEndedSharedCodexRecords,
  recordOfProcess,
  type SharedCodexState,
  sessionEnded,
  sharedAppServer,
  sharedAppServerExit,
  sharedAppServerLater,
  sharedCodexRecordActive,
  sharedCodexRecordFile,
  watchRecord,
} from "./codex-session-record"
import {
  codexStandbyInstallRoot,
  codexStandbyLogFile,
  spawnCodexEnvoyStandby,
} from "./codex-standby"
import { ThreadStartBackoff } from "./codex-start-backoff"
import { codexTakes } from "./codex-takes"
import { threadIdShape } from "./codex-thread-id"
import { callSharedCodexTool, serveSharedCodexTools } from "./codex-tool-link"
import { findTranscript, latestTurnCwd, type TranscriptFollower } from "./codex-transcript"
import { createCodexUserTurnRouter } from "./codex-user-turns"

const CODEX_INSTRUCTIONS =
  "Use Envoy tools to message sessions, subscribe to events or manage role claims. " +
  "For Dispatch work, including asks, use the `dispatch` tool. Load the `using-dispatch` skill for the workflow."

const RECORD_POLL_MS = 250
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

const STANDBY_NOTE =
  "another of this codex process's plugin servers serves its Envoy session, because Codex starts one server per thread and one of them owns the session; after /new, this thread's Envoy tools start once every server started before this one has exited, which for the previous thread's server is thread_unload_delay (60 s by default) after that thread went idle with no subscriber, and messages to this session arrive meanwhile; the dispatch tool works now"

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
  session?: string | (() => string),
): (ms: number) => Promise<DispatchClient | undefined> {
  return async (ms) => {
    const active = activeDispatchSettings(
      (await sessionDispatchSettings(configFile, process.env, { cwd, session })).dispatch,
    )
    return active === null ? undefined : codexDispatchClient(active, ms)
  }
}

export function codexCardNotifier(
  deliver: (item: CodexInboxItem, deliveryKey?: string) => Promise<void>,
): ChannelNotifier {
  return {
    notification({ content, eventId, dispatchMessageId, take, status }, deliveryKey) {
      const item: CodexInboxItem = {
        content,
        ...(eventId === undefined ? {} : { eventId }),
        ...(dispatchMessageId === undefined ? {} : { cardDispatchMessageId: dispatchMessageId }),
        ...(take === undefined ? {} : { take }),
        ...(status === true ? { status } : {}),
      }
      return deliver(item, deliveryKey)
    },
  }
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
  2 * DISPATCH_TOOL_DEADLINE_MS + DISPATCH_WRITE_RETRY.runWithinMs + DISPATCH_WRITE_RETRY.silenceMs

export interface DispatchToolCommand {
  readonly process: string | null
  readonly signIn: string | null
  readonly hostFile: string | null
  readonly secret: string | null
  readonly refusedOptions?: Readonly<Record<string, string>>
}

const SESSION_COMMAND: DispatchToolCommand = {
  hostFile: null,
  process: null,
  secret: null,
  signIn: null,
}

const API_WRITE_REASON =
  "it can send a write whose body names another session as actor; use the named dispatch command for writes, or omit --method to send a GET"
const JOB_RESULT_REASON =
  "it records a CI job result outside the calling session; omit --project to record an issue check result as this session"

export const DISPATCH_TOOL_COMMANDS: Readonly<Record<string, DispatchToolCommand>> = {
  "accept-suggestion": SESSION_COMMAND,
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
  claim: SESSION_COMMAND,
  comment: SESSION_COMMAND,
  config: SESSION_COMMAND,
  constraint: SESSION_COMMAND,
  constraints: SESSION_COMMAND,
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
  finding: SESSION_COMMAND,
  follow: SESSION_COMMAND,
  followers: SESSION_COMMAND,
  "handoff-read": SESSION_COMMAND,
  "handoff-write": SESSION_COMMAND,
  inbox: SESSION_COMMAND,
  issue: SESSION_COMMAND,
  "issue blocker add": SESSION_COMMAND,
  "issue blocker remove": SESSION_COMMAND,
  "issue-update": SESSION_COMMAND,
  issues: SESSION_COMMAND,
  lens: SESSION_COMMAND,
  lenses: SESSION_COMMAND,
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
  "next-issue": SESSION_COMMAND,
  "open-asks": SESSION_COMMAND,
  "parent-approve": SESSION_COMMAND,
  "plan-approve": SESSION_COMMAND,
  plans: SESSION_COMMAND,
  pointer: SESSION_COMMAND,
  "premortem-convert": SESSION_COMMAND,
  priorities: SESSION_COMMAND,
  project: SESSION_COMMAND,
  projects: SESSION_COMMAND,
  proposed: SESSION_COMMAND,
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
  "request-approval": SESSION_COMMAND,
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
  risk: SESSION_COMMAND,
  search: SESSION_COMMAND,
  "send-to-agent": SESSION_COMMAND,
  settle: SESSION_COMMAND,
  "spec-form": SESSION_COMMAND,
  "spec-source": SESSION_COMMAND,
  state: SESSION_COMMAND,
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
  const length = group === undefined ? 1 : Math.min(group.length, args.length)
  return { subcommand: args.slice(0, length).join(" "), rest: args.slice(length) }
}

export function dispatchToolRefusal(args: readonly string[]): string | undefined {
  const [first] = args
  if (first === undefined || first === "--help") return undefined
  const { subcommand, rest } = toolSubcommand(args)
  const entry = Object.hasOwn(DISPATCH_TOOL_COMMANDS, subcommand)
    ? DISPATCH_TOOL_COMMANDS[subcommand]
    : undefined
  if (entry === undefined) {
    return `dispatch: subcommand ${JSON.stringify(subcommand)} is not supported by Codex's dispatch tool. dispatch --help lists CLI commands, not this tool's allowed list; proxy and login require a terminal`
  }
  const reasons = [entry.process, entry.signIn, entry.hostFile, entry.secret].filter(
    (reason): reason is string => reason !== null,
  )
  if (reasons.length > 0) {
    return `dispatch: subcommand ${JSON.stringify(subcommand)} is not allowed through Codex's dispatch tool because it ${reasons.join("; and it ")}`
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

const DISPATCH_TOOL_PATHS: Readonly<Record<string, boolean>> = {
  AGENT_SECRETS_DEVICE_LOGIN_FILE: true,
  AGENT_SECRETS_KEY_DIR: true,
  AGENT_SECRETS_MACHINE_TOKEN_FILE: true,
  AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: true,
  AGENT_SECRETS_SIGNIN_DIR: false,
  CIPHER_TOKEN_FILE: true,
  DISPATCH_BROKER_DPOP_KEY_FILE: false,
  DISPATCH_BROKER_TOKEN_FILE: false,
  DISPATCH_STATE_DIR: false,
  DISPATCH_TOKEN_FILE: false,
  ENVOY_TOKEN_FILE: false,
  HOME: false,
  NODE_EXTRA_CA_CERTS: false,
  SSL_CERT_DIR: false,
  SSL_CERT_FILE: false,
  XDG_STATE_HOME: false,
}

const DISPATCH_TOOL_DEFAULT_PATH = "/usr/local/bin:/usr/bin:/bin"

function absolutePathEntries(path: string | undefined): string {
  const entries = (path ?? "").split(delimiter).filter((entry) => isAbsolute(entry))
  return entries.length > 0 ? entries.join(delimiter) : DISPATCH_TOOL_DEFAULT_PATH
}

export function dispatchCommandEnv(
  baseEnv: Readonly<Record<string, string | undefined>>,
  options: {
    readonly home: string
    readonly sessionId: string
    readonly configFilePath: string | null
  },
): Record<string, string> {
  const env: Record<string, string> = {}
  for (const [name, value] of Object.entries(baseEnv)) {
    if (value === undefined) continue
    if (!Object.hasOwn(DISPATCH_TOOL_PATHS, name)) {
      env[name] = value
      continue
    }
    const path = DISPATCH_TOOL_PATHS[name] ? value.trim() : value
    env[name] = path === "" ? value : resolve(path)
  }
  for (const variable of SESSION_VARIABLES) delete env[variable]
  env["PATH"] = absolutePathEntries(baseEnv["PATH"])
  env["CODEX_HOME"] = options.home
  env["CODEX_THREAD_ID"] = options.sessionId
  env["DISPATCH_HOST"] = "codex"
  if (options.configFilePath !== null) env["ENVOY_CONFIG_FILE"] = options.configFilePath
  return env
}

async function pinOwnDispatchServer(
  env: Record<string, string>,
  configFile: SessionConfigFile,
  ownDirectory: string,
): Promise<boolean> {
  if ((env["DISPATCH_URL"] ?? "") !== "") return true
  delete env["DISPATCH_URL"]
  const url = await sessionDispatchUrl(configFile, env, { cwd: ownDirectory })
  if (url === undefined) return false
  env["DISPATCH_URL"] = url
  return true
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
  return {
    build: await runningBuild(installRoot, stateDirectory, warn),
    codexPid,
    configFile: sessionConfigFile("codex", process.env),
    markerFile: process.env["LEGION_CODEX_THREAD_FILE"],
    podSession,
    podRefusal:
      podSession === undefined || registrant === String(codexPid)
        ? undefined
        : `CODEX_ENVOY_POD_REGISTRATION_PID names ${registrant === undefined ? "no process" : `process ${registrant}`}, not this Codex (process ${codexPid}): only the Codex the pod's launcher started registers the pod session and receives its messages`,
    stateDirectory,
    warn,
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
): Promise<CodexSessionRecord | undefined> {
  return new Promise((done) => {
    const look = (): void => {
      void readCodexSessionRecord(file)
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

export async function runCodexEnvoyServer(): Promise<void> {
  try {
    await serveCodex()
  } finally {
    await beginStop()
  }
}

async function serveCodex(): Promise<void> {
  const codexPid = process.ppid
  const stopping = new AbortController()
  onStop(() => stopping.abort())
  const stopped = (): boolean => stopping.signal.aborted
  const sharedness = observe(sharedAppServerLater(codexPid), stopped)
  const codexStarted = processStartedLater(codexPid)
  const observedCodexStart = observe(codexStarted, stopped)
  let legacy: CodexThreadRuntime | undefined
  let notReady = "this session's Envoy side starts at its first prompt"
  const serverStderr = gatedStderr(() => stopping.signal.aborted)
  const warn = (text: string): void => serverStderr(`envoy-channel: ${text}\n`)
  const options = await codexRuntimeOptions(process.cwd(), codexPid, warn)
  const { build, configFile, stateDirectory } = options
  keepInstall(build, warn)
  const recordFile = codexSessionRecordFile(stateDirectory, codexPid)
  const serversDirectory = codexServersDirectory(stateDirectory, codexPid)
  let self: CodexServerEntry | undefined
  let recheck: ReturnType<typeof setInterval> | undefined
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
    if (options.podRefusal !== undefined) {
      throw new Error(
        `Envoy is off in this Codex: ${options.podRefusal}; its dispatch tool still works`,
      )
    }
    if (await within(sharedness, signal)) {
      return mcpResult(
        await callSharedCodexTool(
          serversDirectory,
          sharedToolCall(thread, name, args),
          AbortSignal.any([stopping.signal, signal]),
        ),
      )
    }
    if (legacy === undefined) throw new Error(`Envoy is not ready: ${notReady}`)
    return mcpResult(await legacy.call(name, args))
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
  let abiServer: HostAbiServer | undefined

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
    notReady = STANDBY_NOTE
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
    notReady =
      "this session's Envoy side starts once Codex records the session at its first prompt; a fork or an ephemeral session, which keeps no transcript, is never registered"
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
    // Start the host-abi server for dispatch and other plugin processes.
    // The pointer file goes into the envoy plugin data directory, where
    // the dispatch plugin's sibling walk discovers it.  The socket
    // directory is stable per codex process.
    const envoyDataDir = pluginDataDirectory(process.env, "codex")
    if (envoyDataDir !== undefined) {
      const socketDir = join(stateDirectory, "host-abi", String(codexPid))
      await mkdir(socketDir, { recursive: true, mode: 0o700 })
      await mkdir(envoyDataDir, { recursive: true, mode: 0o700 })
      abiServer = await startHostAbiServer({
        hostPid: codexPid,
        socketDir,
        pointerFile: join(envoyDataDir, "host-abi.pointer"),
      })
    }
    const optionsWithAbi =
      abiServer !== undefined ? { ...options, hostAbiServer: abiServer } : options
    const shared = await within(sharedness)
    if (shared === undefined) return
    if (shared) {
      await runSharedCodexOwner(serversDirectory, owning, optionsWithAbi, stopping.signal)
    } else {
      const record = await waitForRecord(recordFile, codexStarted, stopping.signal, endedNow)
      if (record === undefined) return
      legacy = startCodexThreadRuntime(record, optionsWithAbi, {
        recordFile,
        endedNow,
        started: codexStarted,
      })
      const abort = (): void => legacy?.stop()
      stopping.signal.addEventListener("abort", abort, { once: true })
      if (stopping.signal.aborted) abort()
      await legacy.done
    }
  } finally {
    void beginStop()
    clearInterval(recheck)
    process.stdin.off("end", stop)
    if (self !== undefined) await unregisterServer(serversDirectory, self).catch(() => undefined)
    await server.close().catch(() => undefined)
    await abiServer?.stop().catch(() => undefined)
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
  const env = dispatchCommandEnv(process.env, {
    configFilePath: configFile.path,
    home,
    sessionId,
  })
  const pinned = await pinOwnDispatchServer(env, configFile, build.directory)
  const turnCwd = pinned
    ? ((await latestTurnCwd(own?.transcript_path ?? (await findTranscript(home, sessionId)))) ??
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
): Promise<void> {
  try {
    await standBy(codexPid, appServerStart, fromHook)
  } finally {
    await beginStop()
  }
}

async function standBy(codexPid: number, appServerStart: string, fromHook: boolean): Promise<void> {
  if (!Number.isSafeInteger(codexPid) || codexPid <= 1) return

  const warn = (text: string): void => void process.stderr.write(`envoy-channel: ${text}\n`)
  const options = await codexRuntimeOptions(
    codexStandbyInstallRoot(process.env) ?? process.cwd(),
    codexPid,
    warn,
  )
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
  readonly build: CodexBuild
  readonly stateDirectory: string
  readonly codexPid: number
  readonly configFile: ReturnType<typeof sessionConfigFile>
  readonly markerFile?: string | undefined
  readonly podSession?: string | undefined
  readonly podRefusal?: string | undefined
  readonly warn: (text: string) => void
  readonly hostAbiServer?: HostAbiServer | undefined
}

interface CodexThreadRuntime {
  readonly done: Promise<void>
  readonly stop: (retainRegistration?: () => Promise<boolean>) => void
  readonly call: (tool: string, args: unknown) => Promise<unknown>
}

async function runSharedCodexOwner(
  serversDirectory: string,
  owner: CodexServerEntry,
  options: CodexRuntimeOptions,
  signal: AbortSignal,
  standbyFor?: string,
): Promise<void> {
  const { stateDirectory, codexPid, warn } = options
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
      const state = await readSharedCodexState(stateDirectory, codexPid, started).catch(
        (error: unknown) => {
          warn(`could not read Codex thread records: ${messageFor(error)}`)
          return undefined
        },
      )
      if (signal.aborted) break
      if (state !== undefined) {
        for (const [thread, slot] of threads) {
          if (state.live.get(thread)?.generation !== slot.generation) slot.runtime.stop()
        }
        backoff.forgetChanged(state.live)
        const ready = state.live
          .entries()
          .filter(([thread]) => !threads.has(thread) && backoff.mayStart(thread))
        // Every live thread gets its own runtime and Envoy registration.
        // The launcher socket is read by exactly one thread: the root,
        // identified by isLauncherReader inside startCodexThreadRuntime.
        // Helpers register with their own bound.session_id and never
        // claim the launcher socket or the pod identity.
        for (const [thread, record] of ready) {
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
        const sessionID = podSession ?? record.session_id
        const { envoy } = await sessionSettings(configFile, process.env, {
          cwd: record.cwd,
          session: sessionID,
          currentSession: podSession !== undefined ? () => podSession : undefined,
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

/**
 * Decide whether this specific thread should read the launcher socket.
 *
 * All threads get runtimes (Envoy session, host-abi registration).
 * But the launcher socket must be read by exactly one thread: the
 * root identified by the thread marker (LEGION_CODEX_THREAD_FILE).
 *
 * When managedSession matches bound.session_id, this is the root and
 * it reads the launcher.  When the marker hasn't been written yet
 * (managedSession is undefined), no thread reads the launcher -- they
 * all run their normal Envoy/host-abi registrations while waiting for
 * the Go daemon to write the marker.
 *
 * When there is no launcher (person at a terminal), no thread reads
 * the launcher; delivery goes through the filesystem inbox.
 */
export function isLauncherReader(
  managedSession: string | undefined,
  boundSessionId: string,
  launcherSocket: string | undefined,
): boolean {
  if (launcherSocket === undefined) return false
  return managedSession !== undefined && managedSession === boundSessionId
}

function startCodexThreadRuntime(
  bound: CodexSessionRecord,
  {
    stateDirectory,
    codexPid,
    configFile,
    build,
    markerFile,
    podSession,
    warn,
    hostAbiServer,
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
  let launcherDelivery: LauncherTurnDelivery | undefined
  const stopping = new AbortController()
  const stopped = Promise.withResolvers<void>()
  let retainRegistration: (() => Promise<boolean>) | undefined
  const stop = (retain?: () => Promise<boolean>): void => {
    if (stopping.signal.aborted) return
    retainRegistration = retain
    stopping.abort()
    delivery?.sessionEnded()
    launcherDelivery?.destroy()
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

  const run = async (): Promise<void> => {
    const marker = markerFile
    // The marker lifecycle drives root identity and launcher access.
    //
    // When no marker exists, managedSession = bound.session_id and
    // isRoot is true: a single-thread session uses podSession at once.
    //
    // When a marker is configured, subscribe to its parent directory
    // BEFORE reading so the watcher survives atomic rename (the Go
    // daemon writes marker.tmp then renames).  Await the first
    // successful read so isRoot, sessionId and phaseRole are correct
    // for the whole runtime.  After the first read the watcher stays
    // live to track replacements; on a change it updates
    // managedSession, rechecks isRoot, and calls id.set(podSession)
    // when this thread becomes root (or id.set(bound.session_id) if
    // it loses root on a replacement).
    let managedSession: string | undefined
    let isRoot = false
    let unwatchMarker: (() => void) | undefined
    // After the first read the watcher stays live for replacements.
    // onMarkerRead is wired after id is constructed so the callback
    // can call id.set(); before that it is a no-op.
    let onMarkerRead: () => void = () => undefined
    if (marker === undefined) {
      managedSession = bound.session_id
      isRoot = true
    } else {
      const { promise: markerArrived, resolve: resolveMarker } = Promise.withResolvers<void>()
      const markerBase = basename(marker)
      const tryReadMarker = (): void => {
        readCodexThreadMarker(marker).then(
          (m) => {
            const prev = managedSession
            managedSession = m.threadId
            isRoot = managedSession === bound.session_id
            if (prev === undefined) resolveMarker()
            else onMarkerRead()
          },
          () => {},
        )
      }
      // Arm watcher before first read: directory subscription survives
      // file creation and atomic rename.
      const watcher = watch(dirname(marker), (_, filename) => {
        if (filename === markerBase || filename === null) tryReadMarker()
      })
      unwatchMarker = () => {
        watcher.close()
        unwatchMarker = undefined
      }
      stopping.signal.addEventListener("abort", () => unwatchMarker?.(), { once: true })
      tryReadMarker()
      await Promise.race([markerArrived, stopped.promise])
    }
    const inbox = codexInboxDirectory(stateDirectory, bound.session_id)
    if (marker === undefined) await discardWaiting(inbox)
    let recordEnded = false
    let ready = false
    let moveTo: (next: CodexSessionRecord) => void = () => undefined
    if (legacy !== undefined)
      stopWatchingRecord = watchRecord(
        legacy.recordFile,
        legacy.started,
        legacy.endedNow,
        (next, ended) => {
          if (next.session_id === record.session_id) {
            if (ended !== recordEnded) {
              recordEnded = ended
              if (ended) delivery?.sessionEnded()
              else
                void delivery?.sessionResumed().catch((error: unknown) => warn(messageFor(error)))
            }
            return
          }
          record = next
          recordEnded = ended
          if (ready) moveTo(next)
        },
        RECORD_POLL_MS,
      )
    // Start the identity with bound.session_id.  codexRoleBroker in
    // sessionSettings checks marker.threadId === sessionName, and the
    // marker's threadId IS the bound thread UUID.  After settings
    // resolve, onMarkerRead (and the initial upgrade below) calls
    // id.set(podSession) when this thread is root.
    const id = new SessionIdentity(bound.session_id, bound.cwd)
    // Wire the replacement callback: when the directory watcher fires
    // after the first read, update identity to match the new marker.
    // The launcher lifecycle callback is composed in after the
    // launcher delivery setup (see onLauncherMarkerChange below).
    let onLauncherMarkerChange: () => void = () => undefined
    onMarkerRead = () => {
      id.set(isRoot ? (podSession ?? bound.session_id) : bound.session_id)
      onLauncherMarkerChange()
    }
    const receiptWaitMs =
      markerFile !== undefined && process.env["LEGION_CODEX_PANE_RECEIPT"] === undefined
        ? 100_000
        : 30_000
    const { dispatch, envoy, notice } = await sessionSettings(configFile, process.env, {
      cwd: bound.cwd,
      session: () => id.id,
      codexPaneWait: AbortSignal.any([stopping.signal, AbortSignal.timeout(receiptWaitMs)]),
      currentSession: () => id.id,
    })
    // Now that sessionSettings has resolved with the thread's own UUID
    // (so codexRoleBroker matched the marker), upgrade the identity to
    // the pod session when this thread is root.  The Envoy registration
    // that happens later will use id.id, which now returns podSession.
    if (isRoot && podSession !== undefined) id.set(podSession)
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
    const takes = codexTakes(stateDirectory, warn)
    let following: string | undefined
    // managedSession was resolved by the marker await (or set
    // synchronously for no-marker).  isRoot is correct here.
    const phaseRole =
      marker !== undefined && isRoot && bound.codex_home === process.env["CODEX_HOME"]
        ? () =>
            codexRelayPhaseSource(
              bound.codex_home,
              bound.session_id,
              marker,
              Number(process.env["LEGION_GENERATION"]),
              stopping.signal,
            )
        : undefined
    const keepManagedHandoff = async ({ inbox, entry }: CodexInboxHandoff): Promise<boolean> => {
      if (phaseRole === undefined) return false
      return await hasPendingCodexHookTake(await phaseRole(), inbox, entry)
    }
    const managedItem = (handoff: ManagedCodexHandoff, attempt?: number): CodexInboxItem => ({
      content: handoff.content,
      dispatchMessageId: handoff.messageId,
      ...(attempt === undefined ? {} : { dispatchAttempt: attempt }),
      take: { sessionId: bound.session_id, messageId: handoff.messageId },
      ...(handoff.eventId === null ? {} : { eventId: handoff.eventId }),
    })
    const planHandoff = (handoff: ManagedCodexHandoff, inbox: string, attempt?: number) => {
      if (handoff.inbox !== inbox)
        throw new Error("The accepted Codex handoff belongs to another inbox")
      return {
        inbox,
        entry: handoff.entry,
        item: managedItem(handoff, attempt),
        stage: handoff.admission === "prepared" && handoff.hostConfirmed === 0,
      }
    }
    if (phaseRole !== undefined) {
      await discardWaiting(inbox, (entry) =>
        keepManagedHandoff({ inbox, entry }).catch((error: unknown) => {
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
      const transcript =
        target.transcript_path ?? (await findTranscript(target.codex_home, target.session_id))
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
      if (follower === undefined && transcript !== null) {
        follow(target.session_id, transcript)
      }
      await takes.queue(
        command(),
        target.session_id,
        registered === null ? item : managedItem(registered),
        transcript,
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
    const codexDelivery = createCodexDelivery({
      inboxDirectory: (sessionId) => codexInboxDirectory(stateDirectory, sessionId),
      managedHookTaken:
        managedSession === bound.session_id
          ? async (sessionId, inbox, entry) =>
              sessionId === managedSession &&
              bound.codex_home === process.env["CODEX_HOME"] &&
              (await hasConfirmedCodexHookTake(
                {
                  home: bound.codex_home,
                  sessionID: sessionId,
                  retryLockedUntil: stopping.signal,
                },
                inbox,
                entry,
              ))
          : undefined,
      prepareManagedHandoff:
        phaseRole === undefined
          ? undefined
          : async ({ inbox, entry }, item) => {
              if (record.session_id !== managedSession || record.codex_home !== bound.codex_home)
                return
              return planHandoff(
                await prepareManagedCodexHandoff(await phaseRole(), inbox, entry, item),
                inbox,
                item.dispatchAttempt,
              )
            },
      resumeManagedHandoff:
        phaseRole === undefined
          ? undefined
          : async (inbox, messageId, eventId) => {
              if (record.session_id !== managedSession || record.codex_home !== bound.codex_home)
                return
              const handoff = await readManagedCodexHandoffOfEvent(
                await phaseRole(),
                messageId,
                eventId,
              )
              return handoff === null ? undefined : planHandoff(handoff, inbox)
            },
      managedHandoffTaken:
        phaseRole === undefined
          ? undefined
          : async ({ inbox, entry }) => {
              const source = await phaseRole()
              const handoff = await readManagedCodexHandoff(source, inbox, entry)
              if (handoff === null) return false
              if (
                handoff.hostConfirmed !== 0 ||
                (await codexRelayDeliveryWasHandled(
                  source.home,
                  source.sessionID,
                  handoff.clientId,
                ))
              )
                return true
              const receipt = await readCodexRelayDelivery(
                source.home,
                source.sessionID,
                handoff.clientId,
              )
              if (receipt?.consumed !== true) return false
              await recordManagedCodexNativeTake(source, handoff.clientId)
              return true
            },
      recoverManagedHandoffs:
        phaseRole === undefined
          ? undefined
          : async (directory) => {
              const recovered: { name: string; item: CodexInboxItem }[] = []
              for (const handoff of await readPreparedCodexHandoffs(await phaseRole(), directory)) {
                const lane = await hookTakeState(directory, handoff.entry)
                if (lane === "server") {
                  recovered.push({ name: handoff.entry, item: managedItem(handoff) })
                } else if (lane === undefined && handoff.reservation === null) {
                  await putInbox(directory, managedItem(handoff), handoff.entry)
                }
              }
              return recovered
            },
      keepManagedHandoff: phaseRole === undefined ? undefined : keepManagedHandoff,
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
            const current = follower
            const target = record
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
      sessionId: runningSession,
      warn,
    })
    delivery = codexDelivery
    let deliver = codexDelivery.deliver

    // When a launcher socket is available AND this thread is the root
    // (marker match), create a launcher delivery that sends turns
    // through the launcher protocol instead of the filesystem inbox.
    // The contract says one socket per agent; the conversation
    // subscription on it is the authoritative source for the current
    // conversation.  Helpers run normal Envoy runtimes but do NOT
    // read the launcher -- only the root does.
    //
    // On a marker replacement the directory watcher fires
    // tryReadMarker, which updates isRoot and calls onMarkerRead.
    // The onLauncherMarkerChange callback (composed below) destroys
    // the former launcher delivery when this thread loses root, and
    // creates a fresh one when it gains root.
    const launcherSocket = launcherSocketPath()
    const bindLauncher = (): void => {
      if (
        launcherSocket === undefined ||
        !isLauncherReader(managedSession, bound.session_id, launcherSocket)
      )
        return
      const ld = createLauncherTurnDelivery({
        socketPath: launcherSocket,
        sessionId: runningSession(),
        rootId: podSession ?? runningSession(),
        warn,
        signal: stopping.signal,
      })
      launcherDelivery = ld
      deliver = async (item, _deliveryKey?) => {
        const result = await ld.deliver(item, stopping.signal)
        if (result.outcome === "confirmed") {
          codexDelivery.turnStarted()
        }
      }
    }
    const unbindLauncher = (): void => {
      if (launcherDelivery !== undefined) {
        launcherDelivery.destroy()
        launcherDelivery = undefined
        deliver = codexDelivery.deliver
      }
    }
    bindLauncher()
    // Wire the marker-replacement callback so that a root change
    // retires the old launcher reader and binds the new root.
    if (marker !== undefined && launcherSocket !== undefined) {
      onLauncherMarkerChange = () => {
        const wasRoot = launcherDelivery !== undefined
        const nowRoot = isLauncherReader(managedSession, bound.session_id, launcherSocket)
        if (wasRoot && !nowRoot) unbindLauncher()
        else if (!wasRoot && nowRoot) bindLauncher()
      }
    }

    // When the host-abi server is running, register this thread and
    // provide a person-turn gate to the user-turn router.  The gate
    // sends PersonTurnEvent data to the dispatch subscriber; the
    // subscriber calls acceptUserTurn and returns a disposition.
    //
    // Three host-abi failure cases:
    //   NO_SUBSCRIBER      -- dispatch was never connected (standalone).
    //                         Return "standalone" so the router falls
    //                         through to in-process acceptance.
    //   SUBSCRIBER_DISCONNECTED -- dispatch was once connected but the
    //                         connection was lost.  Throw so the consumer
    //                         retries when the subscriber reconnects.
    //   Unknown error       -- propagate so the consumer retries.
    let personTurnGate:
      | ((
          rendered: RenderInboundResult,
          frame: UserTurnAcceptFrame | undefined,
          conversation: string | undefined,
        ) => Promise<PersonTurnDisposition | "standalone">)
      | undefined
    if (hostAbiServer !== undefined) {
      hostAbiServer.register({
        session: runningSession(),
        major: 1,
        capabilities: ["person-turn"],
        ...(dispatch.enabled ? {} : { deliveryMode: "standalone" as const }),
      })
      personTurnGate = async (rendered, frame, conversation) => {
        const delivery = rendered.delivery
        if (delivery === undefined) return "standalone"
        const eventData: PersonTurnEvent = {
          type: "person-turn",
          content: rendered.content,
          session: runningSession(),
          conversation: conversation ?? following ?? runningSession(),
          delivery,
          envelopeSource: rendered.envelope?.source ?? "dispatch",
          actor: (rendered.dispatchActor ?? { kind: "user" }) as PersonTurnEvent["actor"],
          ...(frame !== undefined
            ? {
                frame: {
                  storedAt: frame.storedAt,
                  receivedAtMonotonicMs: frame.receivedAtMonotonicMs,
                },
              }
            : {}),
        }
        try {
          const disposition = await hostAbiServer.deliver(runningSession(), delivery.id, eventData)
          if (!disposition.accepted) {
            // Parse the disposition result from the subscriber.
            const result = disposition.result as PersonTurnDisposition | undefined
            if (result !== undefined && typeof result === "object" && "kind" in result) {
              return result
            }
            return { kind: "refused", messageId: delivery.id, reason: String(disposition.result) }
          }
          // Parse the accepted disposition from the subscriber.
          const result = disposition.result as PersonTurnDisposition | undefined
          if (result !== undefined && typeof result === "object" && "kind" in result) {
            return result
          }
          // Fallback: subscriber accepted but didn't return a typed disposition.
          return {
            kind: "accepted",
            messageId: delivery.id,
            body: rendered.content,
            mode: delivery.mode === "steer" ? "steer" : "aside",
            conversation: following ?? runningSession(),
          }
        } catch (err: unknown) {
          if (err instanceof HostAbiDeliveryError) {
            if (err.code === "STANDALONE") {
              // Session explicitly registered as standalone: no subscriber
              // expected.  Fall through to in-process acceptUserTurn.
              return "standalone"
            }
            if (err.code === "NO_SUBSCRIBER" || err.code === "SUBSCRIBER_DISCONNECTED") {
              // Subscriber unavailable or lost.  Throw so the consumer
              // retries when the subscriber reconnects.
              throw new Error(
                `dispatch subscriber unavailable for person-turn ${delivery.id}: ${err.code}`,
              )
            }
          }
          throw err
        }
      }
    }
    if (recordEnded) codexDelivery.sessionEnded()

    const follow = (sessionId: string, path: string | null): void => {
      follower?.stop()
      follower = undefined
      following = sessionId
      if (path === null) return
      follower = followRollout({
        inboxDirectory: codexInboxDirectory(stateDirectory, sessionId),
        onEvent: (event) => {
          takes.observe(event)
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

    moveTo = (next) => {
      if (stopping.signal.aborted) return
      if (podSession === undefined) stream?.rebind(next.session_id)
      follow(next.session_id, next.transcript_path)
      void codexDelivery.rebind(recordEnded).catch((error: unknown) => warn(messageFor(error)))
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
      const dialled = await dialChannelInbound(
        inbound,
        envoy.url,
        () => id.id,
        natsName,
        warn,
        connect,
        stopping.signal,
        () => stopping.signal.aborted,
      )
      connection = dialled.connection
      stopNatsKeeper = dialled.stop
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
        useConnection: (next) => {
          connection = next
          stream?.useConnection(next)
        },
      })
      stream = startCodexAgentStream({
        connection,
        liveView: dialled.liveView,
        sessionId: id.id,
        warn,
        ...(admission === undefined
          ? {}
          : { admitted: (next: string) => admission.admitted(next) }),
      })
      follow(bound.session_id, bound.transcript_path)
      if (generation !== undefined) {
        const published =
          bound.codex_started !== null &&
          (await publishSharedCodexRegistration(
            sharedCodexRecordFile(stateDirectory, codexPid, bound.session_id),
            generation,
            bound.codex_started,
            clientInstanceID,
            stopping.signal,
          ))
        if (!published) {
          stop()
          return
        }
        await requireActive()
      }
      const sessionDispatch = codexSessionDispatch(
        configFile,
        bound.cwd,
        podSession ?? (() => id.id),
      )
      const notifier = codexCardNotifier((item, key) =>
        deliver(item, marker === undefined ? undefined : key),
      )
      const started = await startChannelSession({
        capabilities: () => CODEX_CAPABILITIES,
        client,
        clientInstanceID,
        configFile,
        connection,
        dispatch: sessionDispatch,
        ...(legacy === undefined || podSession !== undefined ? {} : { handoffPid: codexPid }),
        heartbeatMs: envoy.heartbeatMs,
        identity: id,
        ...(followSession === undefined ? {} : { followSession }),
        ...(dialled.reportOutagesTo === undefined
          ? {}
          : { reportOutagesTo: dialled.reportOutagesTo }),
        notifier,
        pluginVersion: installedPluginVersion(build.installedBundle) ?? "source",
        pluginName: CODEX_PACKAGE_NAME,
        router: (state, reply, taken, tell) =>
          createCodexUserTurnRouter({
            ask: async (question) => {
              if (legacy === undefined) await requireActive()
              return askSideQuestion(command(), runningSession(), question)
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
            taken,
            reply,
            sessionId: () => id.id,
            state,
            tell,
            warn,
            personTurnGate,
          }),
        reopen,
        startSignal: stopping.signal,
        stateDirectory,
        title,
        userAgent: CODEX_ENVOY_USER_AGENT,
        ...(dispatch.enabled ? { stampTitle } : {}),
      })
      session = started
      await requireActive()
      void attachCodexEnvoyRole({
        marker: markerFile,
        sessionID: () => id.id,
        client,
        clientInstanceID,
        session: started,
        signal: stopping.signal,
        log: warn,
      }).catch((error: unknown) => {
        if (!stopping.signal.aborted)
          warn(`could not attach the Codex Legion role: ${messageFor(error)}`)
      })
    }
    runtime = { client, clientInstanceID, identity: id, session }
    if (following === undefined) follow(bound.session_id, bound.transcript_path)

    ready = true
    if (record.session_id !== following) moveTo(record)
    if (phaseRole !== undefined && !recordEnded) {
      void follower
        ?.read(AbortSignal.any([stopping.signal, AbortSignal.timeout(TRANSCRIPT_CATCH_UP_MS)]))
        .then(() => codexDelivery.sessionResumed())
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
      stopWatchingRecord()
      follower?.stop()
      stream?.stop()
      stopNatsKeeper()
      // Unregister from host-abi so the dispatch plugin sees a clean
      // disconnect rather than a stale subscription.
      if (hostAbiServer !== undefined) {
        try {
          hostAbiServer.unregister(record.session_id)
        } catch {
          // Best-effort: session teardown should not fail on this.
        }
      }
      const settled = await Promise.allSettled([
        delivery?.stop(),
        session?.shutdown(retainRegistration),
      ])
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
    async call(tool, args) {
      if (stopping.signal.aborted)
        throw new Error("Envoy is not ready: the calling Codex thread has no active session")
      await requireActive()
      if (runtime === undefined) throw new Error(`Envoy is not ready: ${notReady}`)
      return executeEnvoyTool(runtime, tool, args)
    },
  }
}

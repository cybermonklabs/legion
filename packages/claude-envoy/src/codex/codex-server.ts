import { type ChildProcess, spawn } from "node:child_process"
import { unwatchFile, watchFile } from "node:fs"
import { rm } from "node:fs/promises"
import { homedir } from "node:os"
import { delimiter, dirname, isAbsolute, join, relative, resolve, sep } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { DELIVERY_CAPABILITIES } from "@legion/contracts"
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
import { Server } from "@modelcontextprotocol/sdk/server/index.js"
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js"
import { CallToolRequestSchema, ListToolsRequestSchema } from "@modelcontextprotocol/sdk/types.js"
import { connect } from "nats"
import { z } from "zod"
/** The npm package a Codex session runs, which its registrations name. */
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
  postDispatchReply,
  startChannelSession,
} from "../envoy-channel-server"
import { inboundOffChannelSession } from "../envoy-off"
import { channelConnectionName, installedPluginVersion } from "../installed-build"
import { processStarted, SessionIdentity } from "../session-identity"
import { sessionTitle } from "../session-title"
import { gatedStderr } from "../stop-gates"
import {
  admissionHeld,
  hookTakeState,
  nativeAdmissionReady,
  nativeMessageRows,
} from "./codex-admission"
import { type CodexAgentStream, startCodexAgentStream } from "./codex-agent-stream"
import {
  askSideQuestion,
  type CodexCommand,
  codexProcessEnv,
  listNativeHooks,
  readNativeConfigLayers,
} from "./codex-cli"
import { createCodexDelivery } from "./codex-delivery"
import { followRollout } from "./codex-history"
import { type CodexInboxItem, codexInboxDirectory, discardWaiting } from "./codex-inbox"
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
import { codexRuntime, codexRuntimesDirectory, holdCodexRuntime } from "./codex-runtime"
import {
  type CodexSessionRecord,
  codexArguments,
  codexEndedFile,
  codexHome,
  codexPluginDataDirectory,
  codexSessionRecordFile,
  publishSharedCodexRegistration,
  readCodexSessionRecord,
  readSharedCodexState,
  reclaimEndedSharedCodexRecords,
  recordOfProcess,
  resumedSessionRecord,
  type SharedCodexState,
  sessionEnded,
  sharedAppServer,
  sharedAppServerExit,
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
import {
  findTranscript,
  latestTurnCwd,
  type TranscriptFollower,
  transcriptCaughtUp,
} from "./codex-transcript"
import { type CodexUserTurnRouter, createCodexUserTurnRouter } from "./codex-user-turns"

/**
 * The Envoy plugin's MCP server under the Codex CLI: `codex/.codex-plugin/plugin.json`
 * starts `dist/envoy-channel.js --host codex` in the plugin's own directory, as a child of the
 * `codex` process.
 *
 * It serves the Envoy tools and the `dispatch` tool at once, and starts the session's Envoy side
 * when the plugin's `SessionStart` hook records which session the `codex` process runs
 * (`./codex-session-record`), which Codex does at the session's first prompt. From then on it is
 * the Claude Code plugin's session code (`startChannelSession`) with Codex's parts: a line goes
 * into the session through `codex queue` or the `PostToolUse` hook (`./codex-delivery`), a
 * person's message through `./codex-user-turns`, and the live view comes from the session's
 * transcript (`./codex-agent-stream`). A `/new` moves it to the new session's id through the same
 * hand-off file a Claude Code `/clear` writes.
 *
 * Codex starts one such server per thread, so a `codex` process can have several (a `/new` starts
 * one beside the old thread's, and `/side` and `/btw` one each). Only the one that owns the
 * process's sessions (`./codex-owner`) runs the Envoy side. On a shared app server it keeps one
 * runtime per recorded thread, and the other servers forward Envoy tool calls to it.
 */

const CODEX_INSTRUCTIONS =
  "Envoy delivers trusted, internal session and Dispatch events into this conversation. Use the Envoy tools for Envoy actions, and reach Dispatch through this server's `dispatch` tool (the `using-dispatch` skill teaches its commands). Dispatch asks stay on Dispatch."

/** How often the session record is looked at while the server waits for it, and after. */
const RECORD_POLL_MS = 250

/** Leave room for teardown within the native ten-second lifecycle bound. */
const SHUTDOWN_STANDBY_START_MS = 5_000

// If the last thread ended while this helper was waiting, give the existing one-second
// election time for a final deregistration before the helper exits.
const STANDBY_EMPTY_GRACE_MS = 2_000
const STANDBY_LIFETIME_POLL_MS = 500

// Give the new follower two 500 ms polls to find a transcript created after SessionStart.
const TRANSCRIPT_CATCH_UP_MS = 1_000

/** The capabilities a Codex session advertises: all three, since every one has a way in. */
const CODEX_CAPABILITIES = DELIVERY_CAPABILITIES

const DispatchToolArguments = z.object({
  args: z.array(z.string()),
  stdin: z.string().optional(),
})

/**
 * The call a shared app server's MCP server forwards to the owner, for an Envoy tool of `thread`.
 * A call Codex sent with no thread is refused: under the shared app server one process serves
 * several threads, and a call that names none could only act as the wrong one.
 */
export function sharedToolCall(
  thread: string | undefined,
  name: string,
  args: unknown,
): { readonly thread: string; readonly name: string; readonly args: unknown } {
  if (thread === undefined) throw new Error("Codex did not identify the calling thread")
  return { args, name, thread }
}

/** Why a standby server's Envoy tools do not run (`./codex-owner`). */
const STANDBY_NOTE =
  "another of this codex process's plugin servers serves its Envoy session, because Codex starts one server per thread and one of them owns the session; after /new, this thread's Envoy tools start once every server started before this one has exited, which for the previous thread's server is thread_unload_delay (60 s by default) after that thread went idle with no subscriber, and messages to this session arrive meanwhile; the dispatch tool works now"

/** How often the owning server checks it still owns the session. */
const OWNER_RECHECK_MS = 5_000

/** What a Dispatch request of this server names it as: the program and its own package's
 *  release (`codex/package.json`), as claude-envoy's channel server names itself. */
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

/** The Dispatch client this Codex session acts through, read from the session's Dispatch settings
 *  at each use and bounded to `ms`, or undefined while nothing configures Dispatch: the router
 *  accepts a person's message through it, and the channel reads a card's cut body whole through
 *  it (`ChannelSessionOptions.dispatch`). */
export function codexSessionDispatch(
  configFile: SessionConfigFile,
  cwd: string,
): (ms: number) => Promise<DispatchClient | undefined> {
  return async (ms) => {
    const active = activeDispatchSettings(
      (await sessionDispatchSettings(configFile, process.env, { cwd })).dispatch,
    )
    return active === null ? undefined : codexDispatchClient(active, ms)
  }
}

/** Where the channel writes a Codex session's cards: the session's inbox (`deliver`), each naming
 *  the Dispatch message it delivers as `cardDispatchMessageId`, which tags the card's row on the
 *  live view without changing the inbox's wording. */
export function codexCardNotifier(
  deliver: (item: CodexInboxItem) => Promise<void>,
): ChannelNotifier {
  return {
    notification: ({ content, eventId, dispatchMessageId, take }) =>
      deliver({
        content,
        ...(eventId === undefined ? {} : { eventId }),
        ...(dispatchMessageId === undefined ? {} : { cardDispatchMessageId: dispatchMessageId }),
        ...(take === undefined ? {} : { take }),
      }),
  }
}

/**
 * The Codex thread whose turn made a tool call, from the request's `_meta.threadId`.
 * No session record, inherited environment or alternate metadata field can supply its author.
 */
export function callingThread(meta: unknown): string | undefined {
  if (typeof meta !== "object" || meta === null || !("threadId" in meta)) return undefined
  const thread = meta.threadId
  // Checked once here: everything downstream (CODEX_THREAD_ID, the transcript search) takes it.
  return typeof thread === "string" && threadIdShape(thread) ? thread : undefined
}

export function dispatchToolDefinition() {
  return {
    description:
      'Runs an allowed `dispatch` command as this session, outside Codex\'s sandbox. Pass the words after `dispatch` as `args` (for example ["read", "--issue", "LEGION-3"]) and what the command would read on standard input as `stdin` (the text of a here-document given as `--body-file -`). `["--help"]` lists the commands. Answers with what the command printed and its exit code. It runs only the Dispatch commands that start no process the caller names, change no shared sign-in, write no caller-named host file, and act as this session (`dispatch proxy` and `dispatch login` are refused here and belong in a terminal; `dispatch api` sends GET only, with no `--method`; `dispatch result` runs without `--project`). A command that a Dispatch spec defines exits 0 when it wrote or read. It exits 1 when Dispatch refused it, Dispatch failed, the command could not reach Dispatch, its trade for a token at the secrets broker failed, or Dispatch kept no answer for a call that writes nothing (`ANSWER_NOT_KEPT`, which you run again). `dispatch issue blocker add` and `dispatch issue blocker remove` also exit 1 when Dispatch answers without `needs_change` (a Dispatch older than the command), or when their write\'s answer is lost. It exits 2 on a usage error or a session or configuration it cannot use.',
    inputSchema: {
      properties: {
        args: {
          description: "The command's words after `dispatch`.",
          items: { type: "string" },
          type: "array",
        },
        stdin: {
          description: "What the command reads on standard input, where a flag says `-`.",
          type: "string",
        },
      },
      required: ["args"],
      type: "object",
    },
    name: "dispatch",
  }
}

/** How long the plugin lets its `dispatch` command run before it kills it: 13 min 20 s. The
 *  command's client starts a write within its default deadline, and a write Dispatch may still be
 *  running extends that deadline once, to Dispatch's run window and the last answer's silence
 *  bound (`DISPATCH_WRITE_RETRY`); the default deadline once more is the room the process has to
 *  start before its first request and to exit after its last. A kill sooner ends a write Dispatch
 *  still runs, and the agent cannot tell whether it landed. */
const DISPATCH_TOOL_TIMEOUT_MS =
  2 * DISPATCH_TOOL_DEADLINE_MS + DISPATCH_WRITE_RETRY.runWithinMs + DISPATCH_WRITE_RETRY.silenceMs

/**
 * How one `dispatch` CLI subcommand stands under the four host-boundary rules that govern what
 * Codex's pre-approved `dispatch` MCP tool may run outside the sandbox:
 * - `process`: starts a host process whose program, argv or shell text the caller names;
 * - `signIn`: changes the machine's shared sign-in;
 * - `hostFile`: writes a host file at a path the caller names, or replaces a shared credential's
 *   file with another sign-in. The routine refresh of the existing device login is not this; see
 *   `SESSION_COMMAND`;
 * - `secret`: prints a live credential of this machine's, which the tool's answer would carry
 *   into the model's context.
 * Each field is `null` when the command stays inside that rule, or the one-sentence reason it
 * leaves it. The fixed helpers an ordinary command starts keep the `process` rule. The tmux pane
 * lookup and git remote lookups (`../envoy-client/src/dispatch-cwd.ts`) use fixed argv, the calling
 * thread's turn directory and this server's filtered `PATH` (`dispatchCommandEnv`). The `!` token
 * command of the session's own envoy.json (`../envoy-client/src/envoy-config.ts`) runs under
 * `/bin/sh -c` in that file's directory, so `!./get-token` resolves there. This server chooses the
 * file (`ENVOY_CONFIG_FILE`) and sets the environment; no tool argument reaches these helpers.
 * `tests/codex-dispatch-tool.test.ts` lists each one in the bundle with why. The tool runs
 * only a command named in {@link DISPATCH_TOOL_COMMANDS} whose four fields are each `null`, and
 * refuses any option listed in `refusedOptions` (for a command that stays inside the rules on its
 * own, except when that option leaves the calling session or a rule).
 */
export interface DispatchToolCommand {
  readonly process: string | null
  readonly signIn: string | null
  readonly hostFile: string | null
  readonly secret: string | null
  readonly refusedOptions?: Readonly<Record<string, string>>
}

/**
 * A spec command that calls Dispatch as this session, starts no process the caller names, changes
 * no shared sign-in, writes no file the caller names and prints no credential. Besides this session's Dispatch state
 * directory, the one file it may write outside the plugin's own state is the machine's device
 * login, where the configured identity is one (`AGENT_SECRETS_MACHINE_IDENTITY=device-login`):
 * the routine refresh of that existing sign-in rewrites its file, `AGENT_SECRETS_DEVICE_LOGIN_FILE`
 * or `~/.config/legion/device-login.json` (`saveDeviceLogin` in
 * `@legion/cipher-client/device-login`), under its lock beside it, keeping the same sign-in.
 */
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

/**
 * Every subcommand of the bundled `dispatch.js`, classed under the three host-boundary rules. The
 * tool runs a subcommand only when it is listed here with all three rules `null` (so an unknown or
 * newly added subcommand is refused by default). `tests/codex-dispatch-tool.test.ts` holds this
 * table to every subcommand `dispatch.js --help` lists.
 */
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
  "plan-approve": SESSION_COMMAND,
  plans: SESSION_COMMAND,
  pointer: SESSION_COMMAND,
  "premortem-convert": SESSION_COMMAND,
  priorities: SESSION_COMMAND,
  project: SESSION_COMMAND,
  "project-update": SESSION_COMMAND,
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

/** Whether `entry` is allowed to run through Codex's `dispatch` tool. */
export function dispatchCommandAllowed(entry: DispatchToolCommand): boolean {
  return (
    entry.process === null &&
    entry.signIn === null &&
    entry.hostFile === null &&
    entry.secret === null
  )
}

/**
 * The subcommand `args` names, and the words after it: a name of more than one word whose words
 * begin `args` (`commandAt`), and otherwise the first word. Words that begin such a name
 * (`MULTI_WORD_COMMANDS`) but for its last word (`issue blocker`, `issue blocker move`) name that
 * unfinished subcommand, the words given up to the one that differs, which no entry holds, so the
 * tool refuses it as unknown rather than run it as the one-word command its first word is.
 */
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

/**
 * Checks `args` against {@link DISPATCH_TOOL_COMMANDS} before running `dist/dispatch.js`. Returns
 * the refusal line to answer with when the subcommand is not allowed, is unknown, or carries a
 * refused option, and `undefined` when the call may run. Empty `args` and a leading `--help` only
 * print the command list and are allowed.
 */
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

/**
 * File and directory settings that must keep this server's meaning after the child changes cwd.
 * `true` means the owning reader trims the path; `false` means its bytes are the path.
 * Broker paths come from cipher-client's BROKER_VARIABLES (held to this list by the tests);
 * Dispatch/Envoy token files, session state and TLS trust files are read directly by the CLI or Bun.
 * `XDG_CONFIG_HOME` and an inherited `ENVOY_CONFIG_FILE` are left as given: their readers refuse a
 * relative value (`neutralConfig` and `handedConfigPath` in `@legion/envoy-client/envoy-config`),
 * as this server's own `sessionConfigFile` does, so the child refuses where the server did.
 */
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

/** The `PATH` the `dispatch` child gets when no entry of this server's own is absolute. */
const DISPATCH_TOOL_DEFAULT_PATH = "/usr/local/bin:/usr/bin:/bin"

/**
 * The absolute entries of `path`, in order, else {@link DISPATCH_TOOL_DEFAULT_PATH}. An empty or
 * relative entry names a directory of the child's working directory, the calling thread's turn
 * directory, which a checkout fills: there it would choose which `tmux`, `jj` or `git` the CLI's
 * fixed helpers start, outside Codex's sandbox.
 */
function absolutePathEntries(path: string | undefined): string {
  const entries = (path ?? "").split(delimiter).filter((entry) => isAbsolute(entry))
  return entries.length > 0 ? entries.join(delimiter) : DISPATCH_TOOL_DEFAULT_PATH
}

/**
 * The environment handed to `dist/dispatch.js` for a `dispatch` tool call of `sessionId`. Drops
 * every variable a `dispatch` command reads a session id from (`SESSION_VARIABLES`) so attribution
 * comes only from `sessionId` (Codex's calling thread), and sets `DISPATCH_HOST=codex` and
 * `CODEX_THREAD_ID`. Credential and state paths resolve from this server's directory, never from
 * the checkout the child runs in, and `PATH` keeps only its absolute entries
 * (`absolutePathEntries`), so no program of the checkout runs as one of the CLI's helpers.
 */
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

/**
 * Pins the Dispatch server of a `dispatch` tool call to the one this server's own configuration
 * names, so no file in the directory the command runs in chooses it. The command reads a
 * checkout's `.envoy/envoy.json` in its working directory, and no directory above it
 * (`readEnvoyConfig` in `@legion/envoy-client/envoy-config`), and takes that file's server, its
 * token and its `enabled` only while DISPATCH_URL is unset (`dispatchTarget` in
 * `@legion/envoy-client/dispatch-config`). A DISPATCH_URL this server's environment sets is kept;
 * otherwise the one `configFile` and the environment name (`sessionDispatchUrl`), read from
 * `ownDirectory`, is set, which leaves every other source as it was: the chosen file's token goes
 * with its own server's origin. Answers whether a server is pinned; none is where that
 * configuration turns Dispatch off, names none or cannot be located, and the caller then runs the
 * command in `ownDirectory`.
 */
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

/** Runs the plugin's own `dispatch` command (`dist/dispatch.js`) with this server's Bun, outside
 *  Codex's sandbox, and answers its exit code and everything it printed, in order. Bun reads a
 *  `bunfig.toml` (whose `preload` runs code) and `.env` files from the working directory, which is
 *  the calling thread's and so a checkout's: `--config=/dev/null` and `--no-env-file` read neither. */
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
    // A command that exits without reading all of a long stdin raises EPIPE here, which
    // would otherwise end this server; the command's own exit code is the answer.
    child.stdin.on("error", () => undefined)
    child.stdin.end(stdin)
  })
}

/** The plugin's state directory: the one Codex names (`pluginDataDirectory`), else the one it
 *  hands its hooks, worked out from where it installed the plugin, else a directory of the
 *  plugin's own under the person's state home. */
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

/** Where a plugin server or standby runs its build from, once it has started (`runningBuild`). */
interface CodexBuild {
  /** Where Codex installed the build. */
  readonly installRoot: string
  /** The bundle there, whose path names the build (`installedPluginVersion`). */
  readonly installedBundle: string
  /** The directory the build runs from, and this process's working directory: `installRoot`, or
   *  its copy (`./codex-runtime`). Its `dist/dispatch.js` serves the `dispatch` tool. */
  readonly directory: string
  /** The bundle this process runs, in `directory`, which a standby it starts runs too. */
  readonly runningBundle: string
}

/**
 * Where this process runs its build from from now on, given `installRoot`, where Codex installed
 * the build. A process started where Codex installed the build in its plugin cache, which Codex
 * deletes when it installs another version, makes and holds a copy of the build there
 * (`codexRuntime`) and works in it; a standby a server started in that copy holds it too. A build
 * anywhere else runs where it is, as does one whose copy cannot be made, which `warn` says.
 */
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

/** What a plugin server or standby runs with, given `installRoot`, where Codex installed its build
 *  (`runningBuild`). */
async function codexRuntimeOptions(
  installRoot: string,
  codexPid: number,
  warn: (text: string) => void,
): Promise<CodexRuntimeOptions> {
  const stateDirectory = stateDirectoryFor(installRoot)
  return {
    build: await runningBuild(installRoot, stateDirectory, warn),
    codexPid,
    configFile: sessionConfigFile("codex", process.env),
    stateDirectory,
    warn,
  }
}

/** Resolves with the record once the `SessionStart` hook has written it for a session that has not
 *  ended, polling the file. */
function waitForRecord(
  file: string,
  pid: number,
  signal: AbortSignal,
  ended: (sessionId: string) => Promise<boolean>,
): Promise<CodexSessionRecord | undefined> {
  if (signal.aborted) return Promise.resolve(undefined)
  return new Promise((done) => {
    const look = (): void => {
      void readCodexSessionRecord(file)
        .then(async (record) => {
          // A record an earlier process with the same id left behind names no session of this
          // one, and a session that has ended is not registered again (a takeover after `/new`,
          // before the new thread's first prompt).
          if (signal.aborted || record === undefined || !recordOfProcess(record, pid)) return
          if ((await ended(record.session_id)) || signal.aborted) return
          unwatchFile(file, look)
          done(record)
        })
        // A read that failed is tried again at the next poll.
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

/** Resolves with the record of the session the host already runs, once it holds that session's
 *  transcript open: a resume names its session that way, whether the person gave its id, asked
 *  for the last one, or picked it from the list a moment later. */
export function waitForResumedSession(
  pid: number,
  env: Readonly<Record<string, string | undefined>>,
  signal: AbortSignal,
  ended: (sessionId: string) => Promise<boolean>,
  readRecord: typeof resumedSessionRecord = resumedSessionRecord,
): Promise<CodexSessionRecord | undefined> {
  if (signal.aborted) return Promise.resolve(undefined)
  const { promise, resolve } = Promise.withResolvers<CodexSessionRecord | undefined>()
  const timer = setInterval(() => {
    void readRecord(pid, env)
      .then(async (record) => {
        if (signal.aborted || record === undefined || (await ended(record.session_id))) return
        if (signal.aborted) return
        clearInterval(timer)
        resolve(record)
      })
      .catch(() => undefined) // Leave it unbound and retry after a read/ended-state failure.
  }, RECORD_POLL_MS)
  signal.addEventListener(
    "abort",
    () => {
      clearInterval(timer)
      resolve(undefined)
    },
    { once: true },
  )
  return promise
}

export async function runCodexEnvoyServer(): Promise<void> {
  const codexPid = process.ppid
  const shared = sharedAppServer(codexPid)
  let legacy: CodexThreadRuntime | undefined
  let notReady = "this session's Envoy side starts at its first prompt"
  const stopping = new AbortController()
  // The server's tell gate over its stop (`stop`, R24 of dispatch://INFRA-3589): once the stop
  // has begun, a warning of its own is written nowhere. The session reads the same stop from
  // `startSignal`, and the client's stop gate from `stopping.signal` too.
  const serverStderr = gatedStderr(() => stopping.signal.aborted)
  const warn = (text: string): void => serverStderr(`envoy-channel: ${text}\n`)
  // Codex starts the server in the directory it installed the plugin in (`"cwd": "./"`).
  const options = await codexRuntimeOptions(process.cwd(), codexPid, warn)
  const { build, configFile, stateDirectory } = options
  const recordFile = codexSessionRecordFile(stateDirectory, codexPid)
  const serversDirectory = codexServersDirectory(stateDirectory, codexPid)
  /** This server's entry, once `waitForOwnership` published it. */
  let self: CodexServerEntry | undefined
  let recheck: ReturnType<typeof setInterval> | undefined
  /** Whether session `sessionId` of this process has ended (`SessionEnd`'s marker). */
  const endedNow = (sessionId: string): Promise<boolean> =>
    sessionEnded(codexEndedFile(stateDirectory, codexPid, sessionId))

  const server = new Server(MCP_SERVER_INFO, {
    capabilities: { tools: {} },
    instructions: CODEX_INSTRUCTIONS,
  })
  const tools = [...channelToolDefinitions(), dispatchToolDefinition()]
  server.setRequestHandler(ListToolsRequestSchema, async () => ({ tools }))
  server.setRequestHandler(CallToolRequestSchema, async (request, { signal }) => {
    const thread = callingThread(request.params._meta)
    if (request.params.name === "dispatch") {
      const answer = await runDispatchTool(request.params.arguments, thread)
      return {
        content: [{ text: answer.text, type: "text" as const }],
        ...(answer.isError ? { isError: true } : {}),
      }
    }
    const { name, arguments: args } = request.params
    if (shared) {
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

  /** Runs the plugin's `dispatch` command in a child process, as `thread`, the Codex thread
   *  `_meta.threadId` names, and answers what it printed and its exit code. The child runs where
   *  that thread's newest turn ran (else its own session record's directory, else the current
   *  record's, else the person's home) once its Dispatch server is pinned to this server's own,
   *  and in the plugin's own directory when none is. Codex names the thread on every tool call
   *  (`callingThread`), so a fork or a second session of the same process acts as itself and never
   *  as the session Envoy registered. */
  const runDispatchTool = async (
    raw: unknown,
    thread: string | undefined,
  ): Promise<{ readonly text: string; readonly isError?: boolean }> => {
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
    // The record, read now when the server has not seen it yet: the hook writes it before the turn's
    // first request, and the server reads it on a poll.
    const read = shared
      ? await readCodexSessionRecord(sharedCodexRecordFile(stateDirectory, codexPid, thread))
      : await readCodexSessionRecord(recordFile)
    const current = read !== undefined && recordOfProcess(read, codexPid) ? read : undefined
    const sessionId = thread
    const own = current?.session_id === sessionId ? current : undefined
    const home = own?.codex_home ?? codexHome(process.env)
    const env = dispatchCommandEnv(process.env, {
      configFilePath: configFile.path,
      home,
      sessionId,
    })
    // The command runs where the thread's newest turn ran, for its relative paths and its
    // repository, only once its Dispatch server is this server's own; with none, it runs in the
    // plugin's own directory, where no checkout's envoy.json can turn Dispatch on, and no
    // transcript is read for it.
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

  const stop = (): void => stopping.abort()
  const signals = ["SIGTERM", "SIGINT", "SIGHUP"] as const
  process.stdin.once("end", stop)
  for (const signal of signals) process.once(signal, stop)

  try {
    await server.connect(new StdioServerTransport())
    // One server per codex process owns its Envoy session (`./codex-owner`): Codex starts one per
    // thread, and the others stand by, serving their thread's `dispatch` calls, until every server
    // older than them is gone.
    notReady = STANDBY_NOTE
    const owning = await waitForOwnership(
      serversDirectory,
      process.pid,
      processStarted(process.pid) ?? null,
      stopping.signal,
      (entry) => {
        self = entry
      },
      undefined,
      undefined,
      // The tell gate: a look that fails once the stop has begun writes no warning.
      warn,
    )
    if (owning === undefined) return
    notReady =
      "this session's Envoy side starts once Codex records the session at its first prompt; a fork or an ephemeral session, which keeps no transcript, is never registered"
    // The owner looks again every few seconds and warns if it finds another owner, which the order
    // of publication rules out while every entry is readable.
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
    if (shared) {
      await runSharedCodexOwner(serversDirectory, owning, options, stopping.signal)
    } else {
      // A resumed terminal already runs a session whose `SessionStart` hook runs only at the
      // next prompt. It holds that session's transcript open, so the session's Envoy side starts
      // now and a Send accepted before the stop is reconciled without waiting for the person.
      const binding = new AbortController()
      const signal = AbortSignal.any([stopping.signal, binding.signal])
      const record = await Promise.race([
        waitForRecord(recordFile, codexPid, signal, endedNow),
        waitForResumedSession(codexPid, codexProcessEnv(codexPid, process.env), signal, endedNow),
      ])
      binding.abort()
      if (record === undefined) return
      legacy = startCodexThreadRuntime(record, options, { recordFile, endedNow })
      const abort = (): void => legacy?.stop()
      stopping.signal.addEventListener("abort", abort, { once: true })
      if (stopping.signal.aborted) abort()
      await legacy.done
    }
  } finally {
    clearInterval(recheck)
    process.stdin.off("end", stop)
    for (const signal of signals) process.off(signal, stop)
    if (self !== undefined) await unregisterServer(serversDirectory, self).catch(() => undefined)
    await server.close().catch(() => undefined)
  }
}

/** A shared app server can stop its sole MCP child while other threads are loaded. The detached
 *  standby leaves MCP stdio to Codex's own children and takes over the existing owner election. */
export async function runCodexEnvoyStandby(
  codexPid: number,
  appServerStart: string,
  fromHook: boolean,
): Promise<void> {
  if (!Number.isSafeInteger(codexPid) || codexPid <= 1) return

  const warn = (text: string): void => void process.stderr.write(`envoy-channel: ${text}\n`)
  const options = await codexRuntimeOptions(
    codexStandbyInstallRoot(process.env) ?? process.cwd(),
    codexPid,
    warn,
  )
  const { stateDirectory } = options
  const serversDirectory = codexServersDirectory(stateDirectory, codexPid)
  if (!appServerRuns(codexPid, appServerStart)) {
    // A stop can overtake a standby's start: the app server unloaded every thread, and the owner
    // may not have lived to deregister them.
    await deregisterAfterAppServerExit(options, appServerStart)
    return
  }
  if (fromHook) {
    // SessionStart can run while Codex is still starting its normal MCP server.
    await delay(RECORD_POLL_MS)
    if ((await acceptingCodexOwner(serversDirectory)) !== undefined) return
    if (!appServerRuns(codexPid, appServerStart)) {
      await deregisterAfterAppServerExit(options, appServerStart)
      return
    }
  }
  const stopping = new AbortController()
  const stop = (): void => stopping.abort()
  const signals = ["SIGTERM", "SIGINT", "SIGHUP"] as const
  for (const signal of signals) process.once(signal, stop)
  let entry: CodexServerEntry | undefined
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
      // A read failure does not establish that Codex unloaded its threads.
    } finally {
      checking = false
    }
  }
  const lifetime = setInterval(() => void checkLifetime(), STANDBY_LIFETIME_POLL_MS)
  try {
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
    clearInterval(lifetime)
    for (const signal of signals) process.off(signal, stop)
    if (entry !== undefined) await unregisterServer(serversDirectory, entry).catch(() => undefined)
    await deregisterAfterAppServerExit(options, appServerStart)
  }
}

/** Whether app server `codexPid`, started at `started`, still runs. Its command is read too: a
 *  dead, unreaped Linux process can still report its old start time. Its command is gone. */
function appServerRuns(codexPid: number, started: string): boolean {
  return processStarted(codexPid) === started && sharedAppServer(codexPid)
}

/** A stopped app server unloaded every thread. An owner that stopped while it still ran kept its
 *  loaded threads' registrations for the standby, and the standby is the only process that
 *  outlives the app server: one guarded DELETE each, as a runtime's own shutdown sends. A standby
 *  whose app server still runs, or that cannot read whether it exited, leaves them: the threads
 *  may still be loaded. */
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
  readonly warn: (text: string) => void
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
    // Shutdown gets one fresh attempt after any normal provision operation finishes.
    if (shutdown && creatingStandby !== undefined) {
      await creatingStandby.catch(() => {
        // The normal poll reports its failure. Shutdown still needs its own attempt.
      })
    }
    if ((standbyFor !== undefined && !idleExit) || standby?.published === true) return
    creatingStandby ??= (async () => {
      // A sibling plugin server can take over while the app server runs, but it stops with the
      // app server: only a separate standby outlives it to deregister the threads.
      if (await hasSeparateStandby(serversDirectory, owner)) {
        standbyBackoff.ended(serversDirectory)
        if (standby !== undefined) standby.published = true
        return
      }
      if (standby !== undefined || (!shutdown && !standbyBackoff.mayStart(serversDirectory))) return
      if (processStarted(codexPid) !== started) return
      const failed = (text: string): void => {
        // Only publication clears startup failures, not a spawn or time spent unpublished.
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
    // A sibling plugin server stops with the app server; only a separate standby outlives it to
    // deregister the threads.
    if (await hasSeparateStandby(serversDirectory, owner)) return true

    // The stopping marker must precede this final scan: a hook that already saw us accepting
    // left its record for this scan; a later hook sees the marker and prepares a successor.
    // An idle standby must also replace itself when that earlier hook wrote a new thread.
    const { live } = await readSharedCodexState(stateDirectory, codexPid, started)
    // Even one recorded thread needs a successor: Codex can stop this MCP process for an
    // unrecorded ephemeral thread while the recorded thread remains loaded.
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
    // A sibling is trusted only once the app server outlives the deadline.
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
        // An unloaded thread must still leave the registry. A loaded sibling keeps its route
        // until the standby re-registers it with a fresh client instance.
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
        for (const [thread, record] of state.live) {
          // A new load of the same id waits until the old runtime releases its relay and inbox.
          if (threads.has(thread)) continue
          if (!backoff.mayStart(thread)) continue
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

/** A successor cleans registrations the previous owner left when a thread was still loaded, and
 *  a standby that reads that its app server exited, including one that starts after the exit,
 *  cleans every thread's (`deregisterAfterAppServerExit`). Each DELETE names the recorded
 *  instance, so a late cleanup cannot remove a resumed thread. */
export async function cleanEndedSharedRegistrations(
  registrations: SharedCodexState["endedRegistrations"],
  { configFile, warn }: Pick<CodexRuntimeOptions, "configFile" | "warn">,
  backoff: ThreadStartBackoff,
): Promise<void> {
  // Registration files name individual client instances, not thread loads.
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
        const { envoy } = await sessionSettings(configFile, process.env, {
          cwd: record.cwd,
          session: () => record.session_id,
        })
        if (!envoy.enabled) return
        const client = createEnvoyClient({
          baseUrl: envoy.url,
          credential: envoy.credential,
          fetch,
        })
        // Allow a fresh credential while leaving time for the Agents roster's five-second cache.
        await client.unregisterSession({
          sessionID: record.session_id,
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

/** One registration, relay, transcript and queue target. Only the legacy process runtime can
 *  change thread id via a `/new` hand-off. */
function startCodexThreadRuntime(
  bound: CodexSessionRecord,
  { stateDirectory, codexPid, configFile, build, warn }: CodexRuntimeOptions,
  legacy?: { recordFile: string; endedNow: (thread: string) => Promise<boolean> },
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

  const run = async (): Promise<void> => {
    /** Whether the session the record names has ended, as its marker last said. */
    let recordEnded = false
    // Lines an earlier owner of this session left waiting: that server is gone, so no write waits on
    // them, and Envoy sends each one's frame again.
    await discardWaiting(codexInboxDirectory(stateDirectory, bound.session_id))
    /** Whether the session code, the live view and the transcript follower have started; a `/new`
     *  before then is applied once they have. */
    let ready = false
    /** Moves this server's Codex parts to the session `next` names (`/new`): the delivery's turn
     *  state and waiting lines, the live view, and the transcript followed. The Envoy session code
     *  follows the hand-off file the hook wrote beside the record on its own. */
    let moveTo: (next: CodexSessionRecord) => void = () => undefined
    // Watched from now, so a `/new` while the session starts is seen, and read once at once, so an
    // end marked between the bind's own read and this watch is seen too.
    if (legacy !== undefined)
      stopWatchingRecord = watchRecord(
        legacy.recordFile,
        codexPid,
        legacy.endedNow,
        (next, ended) => {
          if (next.session_id === record.session_id) {
            // The same session ended (`SessionEnd`), or runs again (`/resume`). Before the delivery
            // exists, its creation reads `recordEnded` instead.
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
    const id = new SessionIdentity(bound.session_id, bound.cwd)
    const { dispatch, envoy, notice } = await sessionSettings(configFile, process.env, {
      cwd: bound.cwd,
      session: () => id.id,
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

    const command = (): CodexCommand => ({
      codexHome: record.codex_home,
      // Codex's own environment, not this server's: Codex gave this server only `env_vars`.
      env: codexProcessEnv(codexPid, process.env),
      executable: record.codex_executable ?? "codex",
    })
    const client = createEnvoyClient({
      baseUrl: envoy.url,
      credential: envoy.credential,
      noCredential: envoy.noCredential,
      fetch: globalThis.fetch,
      // A listener that asks for no credential answers a request without one as it answers any
      // other, so the only record that this thread's calls carry none is this line.
      withoutCredential: withoutCredentialOncePerSession(
        (line) => {
          warn(`dispatch: ${line}`)
        },
        () => id.id,
      ),
      // The stop gate: once `stop` has begun, no call of the session's registration or role
      // state is sent, the DELETE of the stop apart.
      stopping: () => stopping.signal.aborted,
    })
    const clientInstanceID = newClientInstanceID()
    /** The session the `codex` process runs now, as its record names it: what `codex queue` and the
     *  inbox are addressed by, which moves at `/new` before the Envoy session code adopts the new
     *  id from the hand-off file. */
    const runningSession = (): string => record.session_id
    const takes = codexTakes(stateDirectory, warn)
    let following: string | undefined
    /** The session's router once its channel session made it, which hears each turn's end. */
    let userTurns: CodexUserTurnRouter | undefined
    const codexDelivery = createCodexDelivery({
      inboxDirectory: (sessionId) => codexInboxDirectory(stateDirectory, sessionId),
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
            // A /new may replace the follower while this one reads. Classify only after a fresh
            // read of the follower of the session the record names now, under the same bound.
            if (bindingCurrent()) return bindingCurrent
          }
        }
        try {
          const bindingCurrent = await Promise.race([
            read(),
            delay(TRANSCRIPT_CATCH_UP_MS, undefined, { signal }),
          ])
          if (bindingCurrent === undefined) {
            throw new Error("the Codex transcript is still being read")
          }
          return bindingCurrent
        } finally {
          timer.abort()
        }
      },
      queue: async (item) => {
        const target = record
        if (legacy === undefined) await requireActive()
        const transcript =
          target.transcript_path ?? (await findTranscript(target.codex_home, target.session_id))
        if (target !== record) {
          throw new Error(
            "the Codex session changed while preparing its queue; the message is sent again",
          )
        }
        if (follower === undefined && transcript !== null) {
          follow(target.session_id, transcript)
        }
        await takes.queue(command(), target.session_id, item, transcript)
      },
      sessionId: runningSession,
      nativeRow: async (sessionId, messageId) => {
        const target = record
        const transcript =
          target.session_id === sessionId && target.transcript_path !== null
            ? target.transcript_path
            : await findTranscript(target.codex_home, sessionId)
        return transcript !== null && nativeMessageRows(transcript).has(messageId)
      },
      hookTake: (sessionId, messageId, line) =>
        hookTakeState({ stateDirectory, sessionId }, messageId, line),
      warn,
    })
    delivery = codexDelivery
    /** Defers an unready frame without accepting it or substituting a fallback card. Unlike
     *  synchronize, which treats no follower as read, it waits for a followed transcript. */
    const nativeReady = (): Promise<void> =>
      transcriptCaughtUp(follower, stopping.signal, TRANSCRIPT_CATCH_UP_MS)
    const deliver = codexDelivery.deliver
    // An end the watcher saw before the delivery existed.
    if (recordEnded) codexDelivery.sessionEnded()

    /** Reads the transcript of the session `sessionId` into the delivery's turn state, the takes
     *  and the live view, from its first line, naming each row it delivered from that session's
     *  own inbox; the live view answers "Load earlier turns" from it. A `/new` starts this again on
     *  the new session's transcript and inbox. */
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
            userTurns?.turnEnded()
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
      stream?.rebind(next.session_id)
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
      // Dialled as the Claude Code session's connection is (`dialChannelInbound`): NATS with a
      // seed, no credential, or the session's broker token, which is then kept renewed and, at a
      // `/new`, moved to the new session's (`followSession`) before that session's subjects are
      // taken; or the listener's relay socket, opened again for the new session at a `/new`. A
      // connection that closes for good is replaced as the Claude Code one is (`channelReopener`):
      // Codex starts no plugin server again for a thread whose server lost its connection.
      const natsName = channelConnectionName(
        `codex-envoy-channel-${id.id}`,
        build.installedBundle,
        CODEX_PACKAGE_NAME,
      )
      // Stopping during the token or dial wait ends this runtime's start without failure.
      const dialled = await dialChannelInbound(
        inbound,
        envoy.url,
        () => id.id,
        natsName,
        warn,
        connect,
        stopping.signal,
        // The relay socket opens no socket again once the server's stop has begun.
        () => stopping.signal.aborted,
      )
      connection = dialled.connection
      stopNatsKeeper = dialled.stop
      await requireActive()
      // Which id the connection is admitted as, where its broker token admits one session at a
      // time: the dial's, then each `/new`'s once its move lands. The live view takes a new id's
      // control subject only then (`CodexAgentStreamOptions.admitted`).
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
      // Learn the turn state before accepting forwarded deliveries through the listener.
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
      const sessionDispatch = codexSessionDispatch(configFile, bound.cwd)
      const started = await startChannelSession({
        capabilities: () => CODEX_CAPABILITIES,
        client,
        clientInstanceID,
        configFile,
        connection,
        dispatch: sessionDispatch,
        ...(legacy === undefined ? {} : { handoffPid: codexPid }),
        heartbeatMs: envoy.heartbeatMs,
        identity: id,
        ...(followSession === undefined ? {} : { followSession }),
        ...(dialled.reportOutagesTo === undefined
          ? {}
          : { reportOutagesTo: dialled.reportOutagesTo }),
        notifier: codexCardNotifier(deliver),
        pluginVersion: installedPluginVersion(build.installedBundle) ?? "source",
        pluginName: CODEX_PACKAGE_NAME,
        // The server's own reply below freezes the reply's actor, so the one handed here is unused.
        router: (state, _reply, taken) => {
          userTurns = createCodexUserTurnRouter({
            ask: async (question) => {
              if (legacy === undefined) await requireActive()
              return askSideQuestion(command(), id.id, question)
            },
            deliver,
            dispatch: sessionDispatch,
            expect: (text, messageId, receipt) => stream?.expect(text, messageId, receipt),
            taken,
            // Freeze the reply's actor before a credential lookup can move the live identity.
            reply: (delivery, result, acceptingSessionId) =>
              postDispatchReply(
                { id: id.id, directory: id.directory },
                configFile,
                delivery,
                result,
                CODEX_ENVOY_USER_AGENT,
                acceptingSessionId,
              ),
            sessionId: () => id.id,
            state,
            nativeReady,
            nativeAdmission: {
              ready: async () => {
                const current = record
                if (current.transcript_path === null || current.codex_started === null) return false
                const cwd = (await latestTurnCwd(current.transcript_path)) ?? current.cwd
                return nativeAdmissionReady(
                  { stateDirectory, sessionId: id.id, transcriptPath: current.transcript_path },
                  { pid: codexPid, started: current.codex_started },
                  cwd,
                  build.installRoot,
                  { ...command().env, CODEX_HOME: current.codex_home },
                  codexArguments(codexPid),
                  (overrides) => listNativeHooks(command(), cwd, overrides),
                  (overrides) => readNativeConfigLayers(command(), cwd, overrides),
                )
              },
              held: (messageId) => {
                if (record.transcript_path === null) throw new Error("no native transcript")
                return admissionHeld(
                  {
                    stateDirectory,
                    sessionId: id.id,
                    transcriptPath: record.transcript_path,
                  },
                  messageId,
                )
              },
            },
            wasWritten: (messageId) => stream?.hasWritten(messageId) === true,
            warn,
            log: warn,
          })
          return userTurns
        },
        reopen,
        // Cancel a start still flushing through connection redials when this runtime stops.
        startSignal: stopping.signal,
        stateDirectory,
        title,
        userAgent: CODEX_ENVOY_USER_AGENT,
        ...(dispatch.enabled ? { stampTitle } : {}),
      })
      session = started
      await requireActive()
    }
    runtime = { client, clientInstanceID, identity: id, session }
    if (following === undefined) follow(bound.session_id, bound.transcript_path)

    ready = true
    // A `/new` the record watcher saw while the session was starting.
    if (record.session_id !== following) moveTo(record)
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
      // Finish both teardowns before this owner's successor can drain the inbox.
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

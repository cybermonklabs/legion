import { appendFileSync, mkdirSync, readFileSync, rmSync } from "node:fs"
import { homedir } from "node:os"
import { dirname, join } from "node:path"
import { isDeepStrictEqual } from "node:util"
import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import type { ActiveDispatchConfig } from "@legion/envoy-client/dispatch-config"
import { formatOpenAsksSummary, linkBaseOf } from "@legion/envoy-client/dispatch-execute"
import {
  dispatchFirstSkillFile,
  readDispatchFirstContext,
} from "@legion/envoy-client/dispatch-first"
import {
  registeredCodexSession,
  sessionDirectory,
  writeAtomically,
} from "@legion/envoy-client/dispatch-session-directory"
import { offWithError } from "@legion/envoy-client/envoy-config"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import {
  hasFinalCommandOutcome,
  isSessionAnswersList,
  readSessionAnswers,
  recoverSessionAnswersSnapshot,
  renderSessionAnswers,
  SESSION_ANSWERS_DEADLINE_MS,
  SESSION_ANSWERS_READ_TIMEOUT_MS,
  type SessionAnswersFilterable,
  type SessionAnswersSnapshot,
  sessionAnswersAfterTakes,
  sessionAnswersPrintedTargeted,
  sessionAnswersReadLineFailure,
  sessionAnswersSettled,
} from "@legion/envoy-client/session-answers"
import {
  handedConfigFile,
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
  sessionDispatchUrl,
} from "@legion/envoy-client/session-settings"
import {
  evaluateStaleAsks,
  readStaleAskLedger,
  staleAskThresholdSeconds,
  writeStaleAskLedger,
} from "@legion/envoy-client/stale-asks"
import {
  exportJjSessionAttribution,
  paneAttributionOptions,
  userConfigChain,
} from "@legion/pi-shared/jj-attribution"
import { z } from "zod"
import { version as packageVersion } from "../package.json" with { type: "json" }
import { claudeProjectDirectory, configuredValue, pluginDataDirectory } from "../src/claude-session"
import { claudeSources } from "../src/claude-transcript-sources"
import { codexServersDirectory, serverDefaults } from "../src/codex/codex-owner"
import { codexHome, codexProcessId, commandLine } from "../src/codex/codex-session-record"
import { codexServerEnv, codexServerReceived } from "../src/codex/codex-standby"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { findsCredentialPaths, ownDispatchCommand } from "../src/codex/dispatch-command-env"
import { readRecordedTakes, readRecordedTakesFile } from "../src/recorded-takes"
import {
  forgetNotesOf,
  noteClearedSession,
  procStarted,
  type ServedBefore,
  sessionHandoffFile,
  takeSessionHandoff,
} from "../src/session-identity"
import { recordChosenTitle, touchStateFile } from "../src/session-state"
import { shorterInterval } from "../src/shorter-interval"
import { readTakenMessages } from "../src/taken-messages"
import {
  keepTranscriptSources,
  pruneKeptSources,
  reportUnkeptSources,
  SOURCES_READ_MS,
} from "../src/transcript-sources"
import { updateAnsweredMarked } from "../src/update-answered-marker"
import { readUserTurnState, userTurnStateFile } from "../src/user-turn-state"
import {
  awaitReader,
  DEVICE_LOGIN_READ,
  leavesReadToReader,
  type OpenAsksRead,
  openAsksFromReader,
  READER_LOCK,
  READER_OUTCOME,
  READER_POLL_MS,
  type ReaderOutcome,
  readOpenAsks,
  takeReaderLock,
} from "./detached-reader"
import { endOnceWritten, holdsDeviceLoginLock } from "./end-once-written"
import { parseHookArguments } from "./hook-arguments"
import {
  JJ_BASE_CHAIN_TIMEOUT_MS,
  JJ_BASE_CHAIN_TIMEOUT_VARIABLE,
  OPEN_ASKS_TIMEOUT_MS,
  OPEN_ASKS_TIMEOUT_VARIABLE,
} from "./open-asks-bounds"

scrubProcessStreams()

const HOOKS_USER_AGENT = `claude-envoy-hooks/${packageVersion}`

const OpenAsksInput = z.object({
  session_id: z.string().min(1),
  cwd: z.string().optional(),
  session_title: z.string().optional(),
  source: z.string().optional(),
  transcript_path: z.string().optional(),
})
const DispatchFirstInput = z.object({
  hook_event_name: z.enum(["SessionStart", "SubagentStart"]),
  session_id: z.string().optional(),
  cwd: z.string().optional(),
})
const AnswersInput = DispatchFirstInput.extend({ session_id: z.string().min(1) })

const ANSWERS_BY_MS = SESSION_ANSWERS_DEADLINE_MS
const ANSWERS_LEAST_WAIT_MS = 150
const ANSWERS_SETTLE_MS = 50
const { host: HOST, mode, modeArguments } = parseHookArguments(process.argv.slice(2))
const podSession = HOST === "codex" ? registeredCodexSession(process.env) : undefined

const REFRESH_READ_MS = 12_000
const ANSWERS_TIMING_FILE = "ENVOY_ANSWERS_TIMING_FILE"
let startedRefresher: { readonly pid: number; readonly started: string | null } | null = null
const armedWaits: {
  readonly kind: "refresher" | "read" | "settle"
  readonly at: number
  readonly ms: number
  readonly limit: number
}[] = []

function armedWait(
  kind: "refresher" | "read" | "settle",
  limit: number,
  { capMs = Number.POSITIVE_INFINITY, leastMs = 0, at = performance.now() } = {},
): number {
  const ms = Math.max(leastMs, Math.min(capMs, Math.max(0, Math.round(limit - at))))
  if (process.env[ANSWERS_TIMING_FILE] !== undefined) armedWaits.push({ kind, at, ms, limit })
  return ms
}

function writeAnswersTiming(timing: Record<string, number | null>): void {
  const timingFile = process.env[ANSWERS_TIMING_FILE]
  if (timingFile === undefined) return
  try {
    writeAtomically(
      timingFile,
      JSON.stringify({ ...timing, waits: armedWaits, refresher: startedRefresher }),
    )
  } catch {}
}

function nameRefresher(pid: number): void {
  if (process.env[ANSWERS_TIMING_FILE] === undefined) return
  startedRefresher = { pid, started: procStarted(pid) ?? null }
  writeAnswersTiming({})
}

function agentShellVariables(chosen: SessionConfigFile): {
  readonly DISPATCH_HOST: "claude"
  readonly ENVOY_CONFIG_FILE?: string
} {
  return chosen.path === null
    ? { DISPATCH_HOST: "claude" }
    : { DISPATCH_HOST: "claude", ENVOY_CONFIG_FILE: chosen.path }
}

const JJ_CONFIG_EXPORT = "export JJ_CONFIG="

function singleQuoted(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`
}

function envFileText(envFile: string): string {
  try {
    return readFileSync(envFile, "utf8")
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error
    return ""
  }
}

function appendLine(envFile: string, written: string, line: string): void {
  const separator = written === "" || written.endsWith("\n") ? "" : "\n"
  appendFileSync(envFile, `${separator}${line}\n`)
}

function appendOnce(envFile: string, line: string): void {
  const written = envFileText(envFile)
  if (written.split("\n").includes(line)) return
  appendLine(envFile, written, line)
}

function replaceOnce(envFile: string, prefix: string, line: string): void {
  const written = envFileText(envFile)
  const lines = written.split("\n")
  const at = lines.findIndex((existing) => existing.startsWith(prefix))
  if (at === -1) {
    appendLine(envFile, written, line)
    return
  }
  if (lines[at] === line) return
  lines[at] = line
  writeAtomically(envFile, lines.join("\n"))
}

async function keepSources(
  input: z.infer<typeof OpenAsksInput>,
  previous: ServedBefore,
): Promise<void> {
  const { source, transcript_path: transcript } = input
  if (transcript === undefined) return
  await reportUnkeptSources(async () => {
    await keepTranscriptSources({
      session: configuredValue(process.env["ENVOY_SESSION_ID"]) ?? input.session_id,
      sources: (kept) =>
        claudeSources({
          claudeSession: input.session_id,
          configDir: dirname(dirname(dirname(transcript))),
          kept,
          inPane: process.env["LEGION_CLAUDE_BRIDGE_SESSION"] === input.session_id,
          launch: () => commandLine(process.ppid),
          previous,
          readUntil: performance.now() + SOURCES_READ_MS,
          source,
          transcript,
        }),
      transcript,
    })
    await pruneKeptSources(dirname(transcript))
  })
}

async function recordSession(input: z.infer<typeof OpenAsksInput>): Promise<void> {
  const pluginData = configuredValue(process.env["CLAUDE_PLUGIN_DATA"])
  if (pluginData === undefined) return keepSources(input, { kind: "unknown" })
  const handoff = sessionHandoffFile(pluginData, process.ppid)
  let previous: ServedBefore = { kind: "unknown" }
  try {
    if (input.source === "clear") await noteClearedSession(pluginData, handoff, input.session_id)
    if (input.source === "resume") await forgetNotesOf(pluginData, input.session_id)
  } catch (error) {
    process.stderr.write(
      `envoy: could not record which session replaces which — ${messageFor(error)}\n`,
    )
  }
  try {
    const isFork = input.source === "fork"
    previous = await takeSessionHandoff(handoff, process.ppid, input.session_id, isFork)
  } catch (error) {
    process.stderr.write(`envoy: could not record the session id — ${messageFor(error)}\n`)
  }
  await keepSources(input, previous)
  if (input.transcript_path !== undefined) await touchStateFile(handoff).catch(() => undefined)
}

async function openAsks(raw: unknown): Promise<void> {
  const input = OpenAsksInput.parse(raw)
  await recordSession(input)
  const envFile = process.env["CLAUDE_ENV_FILE"]
  const chosen = sessionConfigFile(HOST, process.env)
  if (envFile) {
    const shell = agentShellVariables(chosen)
    appendOnce(envFile, `export DISPATCH_HOST=${shell.DISPATCH_HOST}`)
    if (shell.ENVOY_CONFIG_FILE !== undefined) {
      appendOnce(envFile, `export ENVOY_CONFIG_FILE=${singleQuoted(shell.ENVOY_CONFIG_FILE)}`)
    }
    const stateDir = process.env["LEGION_STATE_DIR"]
    if (stateDir) {
      try {
        const chain = await exportJjSessionAttribution(input.session_id, stateDir, {
          ...paneAttributionOptions(process.env),
          resolveBase: () =>
            userConfigChain(
              shorterInterval(
                process.env,
                JJ_BASE_CHAIN_TIMEOUT_VARIABLE,
                JJ_BASE_CHAIN_TIMEOUT_MS,
                warnOnStderr,
              ),
            ),
        })
        if (chain !== undefined) {
          replaceOnce(envFile, JJ_CONFIG_EXPORT, `${JJ_CONFIG_EXPORT}${singleQuoted(chain)}`)
        }
      } catch (error) {
        process.stderr.write(`envoy: could not export the jj attribution — ${messageFor(error)}\n`)
      }
    }
  }
  try {
    await recordChosenTitle(input.session_id, input.session_title)
  } catch (error) {
    process.stderr.write(`envoy: could not record the session title — ${messageFor(error)}\n`)
  }

  const directory = claudeProjectDirectory(
    { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
    input.cwd ?? process.cwd(),
  )
  const session = podSession ?? input.session_id
  const { dispatch, warnings, missing } = await sessionDispatchSettings(chosen, process.env, {
    cwd: directory,
    session,
  })
  for (const warning of warnings) process.stdout.write(`envoy: ${warning}\n`)
  if (dispatch.enabled) {
    const read = await openAsksRead(dispatch, session, directory)
    process.stdout.write(
      "snapshot" in read
        ? `Dispatch authored-ask summary:\n${formatOpenAsksSummary(read.snapshot, linkBaseOf(dispatch.publicUrl ?? dispatch.url), { asOf: read.asOf })}\n`
        : `Dispatch authored-ask summary unavailable: ${read.reason}\n`,
    )
  } else if (dispatch.error !== null) {
    process.stdout.write(`Dispatch authored-ask summary unavailable: ${dispatch.error}\n`)
  } else if (
    missing?.oldUserFileNotice !== undefined &&
    dispatch.notice.endsWith(missing.oldUserFileNotice)
  ) {
    process.stdout.write(`Dispatch authored-ask summary unavailable: ${dispatch.notice}\n`)
  }
}

async function dispatchFirst(raw: unknown): Promise<void> {
  const input = DispatchFirstInput.parse(raw)
  const directory = claudeProjectDirectory(
    { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
    input.cwd ?? process.cwd(),
  )
  const chosen = sessionConfigFile(HOST, process.env)
  const { dispatch } = await sessionDispatchSettings(chosen, process.env, {
    cwd: directory,
    session: input.session_id,
  })
  if (!dispatch.enabled) {
    return
  }
  const pluginRoot = configuredValue(process.env["CLAUDE_PLUGIN_ROOT"])
  if (pluginRoot === undefined) {
    throw new Error("CLAUDE_PLUGIN_ROOT is unset; Claude Code sets it for every plugin hook")
  }
  process.stdout.write(
    JSON.stringify({
      hookSpecificOutput: {
        hookEventName: input.hook_event_name,
        additionalContext: readDispatchFirstContext(
          dispatchFirstSkillFile(join(pluginRoot, "skills")),
        ),
      },
    }),
  )
}

const NoNativeAskInput = z.object({
  tool_name: z.string(),
  session_id: z.string().optional(),
  cwd: z.string().optional(),
})

const NATIVE_ASK_TOOLS: Readonly<Record<typeof HOST, readonly string[]>> = {
  claude: ["AskUserQuestion"],
  codex: ["request_user_input", "request_user_input_async", "send_message_to_user_async"],
}

async function nativeAskDispatch({
  session_id,
  cwd = process.cwd(),
}: z.infer<typeof NoNativeAskInput>) {
  if (HOST === "codex") {
    const pluginData = pluginDataDirectory(process.env, HOST)
    if (pluginData === undefined) return undefined
    const defaults = await serverDefaults(
      codexServersDirectory(pluginData, codexProcessId()),
      codexServerReceived(process.env).settings,
    ).catch(() => undefined)
    if (defaults === undefined) return undefined
    const server = codexServerEnv(process.env, defaults)
    if (!findsCredentialPaths(server)) return undefined
    const pluginDirectory = configuredValue(process.env["PLUGIN_ROOT"])
    if (pluginDirectory === undefined) {
      throw new Error("PLUGIN_ROOT is unset; Codex sets it for every plugin hook")
    }
    const file = sessionConfigFile(HOST, server)
    const { env, isPinned } = await ownDispatchCommand(file, {
      baseEnv: server,
      home: codexHome(server),
      sessionId: session_id ?? "",
      pluginDirectory,
    })
    const settings = await sessionDispatchSettings(file, env, {
      cwd: isPinned ? cwd : pluginDirectory,
      session: session_id,
      tokenFiles: true,
    })
    const { dispatch } = settings
    if (!dispatch.enabled) return settings
    try {
      await dispatch.credential.headers(
        "GET",
        `${dispatch.url}/api/v1/whoami`,
        session_id,
        AbortSignal.timeout(15_000),
      )
    } catch {
      return undefined
    }
    return settings
  }
  const shell = { ...process.env, ...agentShellVariables(sessionConfigFile(HOST, process.env)) }
  const file = handedConfigFile(shell) ?? sessionConfigFile(HOST, shell)
  return await sessionDispatchSettings(file, shell, { cwd, session: session_id, tokenFiles: true })
}

async function noNativeAsk(raw: unknown): Promise<void> {
  const input = NoNativeAskInput.parse(raw)
  if (!NATIVE_ASK_TOOLS[HOST].includes(input.tool_name)) return
  const settings = await nativeAskDispatch(input)
  if (settings?.dispatch.enabled !== true) return
  const instead =
    input.tool_name === "send_message_to_user_async"
      ? "ask the person with `dispatch ask` instead, and give an update with `dispatch comment`. If that cannot post it, write to the person in your reply."
      : "ask the person with `dispatch ask` instead. If that cannot post the question, ask the person in your reply."
  process.stdout.write(
    JSON.stringify({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason: `${input.tool_name} is off because Dispatch is on in this directory: ${instead}`,
      },
    }),
  )
}

function warnOnStderr(text: string): void {
  process.stderr.write(`envoy: ${text}\n`)
}

const StopInput = z.object({
  session_id: z.string().min(1),
  cwd: z.string().optional().catch(undefined),
  stop_hook_active: z.unknown(),
})

async function stopOpenAsks(text: string): Promise<void> {
  try {
    const input = StopInput.parse(JSON.parse(text))
    if (input.stop_hook_active === true) return
    const thresholdSeconds = staleAskThresholdSeconds(process.env)
    if (thresholdSeconds === 0) return
    const session = podSession ?? input.session_id
    const stateDirectory = sessionDirectory(process.env, session)
    if (updateAnsweredMarked(stateDirectory)) return
    const directory = claudeProjectDirectory(
      { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
      input.cwd ?? process.cwd(),
    )
    const { dispatch } = await sessionDispatchSettings(
      sessionConfigFile(HOST, process.env),
      process.env,
      { cwd: directory, session },
    )
    if (!dispatch.enabled) {
      if (dispatch.error !== null) {
        process.stderr.write(
          `envoy: the turn-end stale-ask check has no Dispatch — ${dispatch.error}\n`,
        )
      }
      return
    }
    const read = await openAsksRead(dispatch, session, directory)
    if ("reason" in read) {
      process.stderr.write(
        `envoy: the turn-end stale-ask check sent no reminder — ${read.reason}\n`,
      )
      return
    }
    const { snapshot } = read
    const ledger = readStaleAskLedger(stateDirectory)
    const { prompt, nextLedger } = evaluateStaleAsks(snapshot, ledger, {
      thresholdSeconds,
      linkBase: linkBaseOf(dispatch.publicUrl ?? dispatch.url),
      nowMs: Date.now(),
      host: HOST,
    })
    if (!isDeepStrictEqual(ledger.prompted, nextLedger.prompted)) {
      writeStaleAskLedger(stateDirectory, nextLedger)
    }
    if (prompt !== null) {
      process.stdout.write(JSON.stringify({ decision: "block", reason: prompt }))
    }
  } catch (error) {
    process.stderr.write(
      `envoy: the turn-end stale-ask check sent no reminder — ${messageFor(error)}\n`,
    )
  }
}

function openAsksBoundMs(): number {
  return shorterInterval(
    process.env,
    OPEN_ASKS_TIMEOUT_VARIABLE,
    OPEN_ASKS_TIMEOUT_MS,
    warnOnStderr,
  )
}

async function openAsksRead(
  dispatch: ActiveDispatchConfig,
  session: string,
  cwd: string,
): Promise<OpenAsksRead> {
  if (leavesReadToReader(dispatch)) {
    return openAsksFromReader({
      entry: Bun.main,
      session,
      cwd,
      host: HOST,
      dispatchUrl: dispatch.url,
      waitMs: openAsksBoundMs(),
    })
  }
  return readOpenAsks(dispatch, session, {
    deadlineMs: openAsksBoundMs(),
    userAgent: HOOKS_USER_AGENT,
  })
}

type Refreshed =
  | {
      readonly text: string | undefined
      readonly notice: string | undefined
      readonly snapshot?: SessionAnswersSnapshot | undefined
      readonly reason?: string | undefined
    }
  | { readonly reason: string }

async function refreshedAnswers(
  session: string,
  cwd: string,
  left: { readonly url: string; readonly what: string; readonly deviceLogin: boolean },
  startedAt: number,
  by: number,
): Promise<Refreshed> {
  const waited = await awaitReader({
    entry: Bun.main,
    session,
    cwd,
    host: HOST,
    leaveTree: left.deviceLogin,
    dispatchUrl: left.url,
    since: startedAt,
    by,
    what: left.what,
    pause: (now) => armedWait("refresher", by, { capMs: READER_POLL_MS, at: now }),
    started: nameRefresher,
  })
  if ("reason" in waited) return waited
  const { outcome } = waited
  const text = outcome.text ?? undefined
  const notice = outcome.notice ?? undefined
  const reason =
    outcome.reason ?? (text === undefined ? undefined : sessionAnswersReadLineFailure(text))
  if (outcome.snapshot !== undefined || text === undefined || !isSessionAnswersList(text)) {
    return { text, notice, snapshot: outcome.snapshot ?? undefined, reason }
  }
  const snapshot = recoverSessionAnswersSnapshot(text, {
    session,
    url: left.url,
    env: process.env,
    reason,
  })
  if (snapshot !== undefined) {
    const { text: list } = renderSessionAnswers(snapshot.items, snapshot.options)
    return { text: list, notice, snapshot, reason }
  }
  return {
    reason:
      "the refresher's list came from an earlier release and could not be checked against this session's takes",
  }
}

async function answersAfterTakes<Read extends SessionAnswersFilterable>(
  read: Read,
  session: string,
): Promise<Read> {
  if (read.snapshot === undefined) return read
  const candidates = new Set<string>()
  for (const item of sessionAnswersPrintedTargeted(read.snapshot)) {
    if (!hasFinalCommandOutcome(item)) candidates.add(item.id)
  }
  if (candidates.size === 0) return read
  let taken = new Set<string>()
  try {
    const directory = pluginDataDirectory(process.env, HOST)
    if (directory === undefined) throw new Error("the plugin's state directory is unset")
    const [markers, legacy, recorded] = await Promise.all([
      readTakenMessages(directory, session, candidates),
      readUserTurnState(userTurnStateFile(directory, session)),
      HOST === "claude"
        ? readRecordedTakes(
            configuredValue(process.env["CLAUDE_CONFIG_DIR"]) ?? join(homedir(), ".claude"),
            session,
          )
        : readRecordedTakesFile(codexHostRecordsFile(directory, session), session),
    ])
    taken = new Set([...markers, ...recorded, ...legacy.rows.map((row) => row.message_id)])
  } catch (error) {
    process.stderr.write(
      `envoy: could not read message takes; targeted messages without a final command outcome left out — ${messageFor(error)}\n`,
    )
  }
  return sessionAnswersAfterTakes(read, taken)
}

async function answersMessage(
  session: string,
  cwd: string,
  startedAt: number,
  by: number,
): Promise<{ readonly text: string | undefined; readonly notice?: string | undefined }> {
  const file = sessionConfigFile(HOST, process.env)
  let { dispatch } = await sessionDispatchSettings(file, process.env, {
    cwd,
    commands: "kept",
    session,
  })
  let left:
    | { readonly url: string; readonly what: string; readonly deviceLogin: boolean }
    | undefined
  if (dispatch.enabled) {
    if (leavesReadToReader(dispatch)) {
      left = { url: dispatch.url, what: DEVICE_LOGIN_READ, deviceLogin: true }
    }
  } else if (dispatch.error !== null) {
    const url = await sessionDispatchUrl(file, process.env, { cwd })
    if (url !== undefined) left = { url, what: `a "!" command in envoy.json`, deviceLogin: false }
  }
  if (left !== undefined) {
    const refreshed = await refreshedAnswers(session, cwd, left, startedAt, by)
    if ("text" in refreshed) return answersAfterTakes(refreshed, session)
    dispatch = offWithError(refreshed.reason)
  }
  const read = await readSessionAnswers({
    session,
    dispatch,
    dispatchUrl: left?.url,
    env: process.env,
    userAgent: HOOKS_USER_AGENT,
    includeSnapshot: true,
    deadlineMs: armedWait("read", by, { leastMs: ANSWERS_LEAST_WAIT_MS }),
  })
  return answersAfterTakes(read, session)
}

async function answers(text: string): Promise<never> {
  const began = performance.now()
  const by = Math.max(ANSWERS_BY_MS, began + ANSWERS_LEAST_WAIT_MS)
  const startedAt = Date.now() - performance.now()
  let printed: number | null = null
  try {
    const input = AnswersInput.parse(JSON.parse(text))
    const session = podSession ?? input.session_id
    const directory = claudeProjectDirectory(
      { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
      input.cwd ?? process.cwd(),
    )
    const { text: message, notice } = await answersMessage(session, directory, startedAt, by)
    if (notice !== undefined) process.stderr.write(`envoy: ${notice}\n`)
    if (message !== undefined) {
      await Bun.write(
        Bun.stdout,
        JSON.stringify({
          hookSpecificOutput: {
            hookEventName: input.hook_event_name,
            additionalContext: message,
          },
        }),
      )
    }
    printed = performance.now()
    await Promise.race([
      sessionAnswersSettled(session),
      Bun.sleep(armedWait("settle", by + ANSWERS_SETTLE_MS)),
    ])
  } catch (error) {
    process.stderr.write(`envoy: people's answers were not added — ${messageFor(error)}\n`)
  }
  writeAnswersTiming({ began, printed, ended: performance.now(), deadline: by })
  process.exit(0)
}

async function readerOpenAsks(
  dispatch: ActiveDispatchConfig,
  session: string,
): Promise<NonNullable<ReaderOutcome["open_asks"]>> {
  const startedAt = Date.now()
  const read = await readOpenAsks(dispatch, session, {
    deadlineMs: SESSION_ANSWERS_READ_TIMEOUT_MS,
    userAgent: HOOKS_USER_AGENT,
  })
  return "reason" in read
    ? { failure: read.reason, started_at: startedAt }
    : { snapshot: read.snapshot, as_of: read.asOf ?? null, started_at: startedAt }
}

async function answersRefresh(session: string, cwd: string): Promise<void> {
  process.on("SIGTERM", () => {
    if (!holdsDeviceLoginLock()) process.exit(143)
  })
  try {
    const directory = sessionDirectory(process.env, session)
    mkdirSync(directory, { recursive: true, mode: 0o700 })
    const lock = join(directory, READER_LOCK)
    if (takeReaderLock(lock)) {
      try {
        const file = sessionConfigFile(HOST, process.env)
        const dispatchUrl = (await sessionDispatchUrl(file, process.env, { cwd, session })) ?? null
        const { dispatch } = await sessionDispatchSettings(file, process.env, { cwd, session })
        const [read, openAsksRead] = await Promise.all([
          readSessionAnswers({
            session,
            dispatch,
            env: process.env,
            userAgent: HOOKS_USER_AGENT,
            deadlineMs: REFRESH_READ_MS,
            includeSnapshot: true,
          }),
          dispatch.enabled && leavesReadToReader(dispatch)
            ? readerOpenAsks(dispatch, session)
            : null,
        ])
        const outcome: ReaderOutcome = {
          finished_at: Date.now(),
          dispatch_url: dispatchUrl,
          text: read.text ?? null,
          notice: read.notice ?? null,
          snapshot: read.snapshot ?? null,
          reason: read.reason ?? null,
          open_asks: openAsksRead,
        }
        writeAtomically(join(directory, READER_OUTCOME), JSON.stringify(outcome))
      } finally {
        rmSync(lock, { force: true })
      }
    }
  } catch (error) {
    process.stderr.write(`envoy: answers-refresh: ${messageFor(error)}\n`)
  } finally {
    await endOnceWritten()
  }
}

if (mode === "answers-refresh") {
  const [session, cwd] = modeArguments
  if (session === undefined || cwd === undefined) {
    throw new Error("session-hook: answers-refresh takes a session id and a directory")
  }
  await answersRefresh(session, cwd)
} else {
  if (
    mode !== "open-asks" &&
    mode !== "dispatch-first" &&
    mode !== "no-native-ask" &&
    mode !== "answers" &&
    mode !== "stop-open-asks"
  ) {
    throw new Error(
      `session-hook: unknown mode ${JSON.stringify(mode)}; hooks.json names open-asks, dispatch-first or answers at a session's start, no-native-ask before a call of the runtime's own question tools, and stop-open-asks at a turn's end`,
    )
  }
  const text = await Bun.stdin.text()
  if (mode === "answers") await answers(text)
  if (mode === "dispatch-first") {
    await dispatchFirst(JSON.parse(text))
  } else if (mode === "no-native-ask") {
    await noNativeAsk(JSON.parse(text))
  } else {
    if (mode === "stop-open-asks") await stopOpenAsks(text)
    else await openAsks(JSON.parse(text))
    await endOnceWritten()
  }
}

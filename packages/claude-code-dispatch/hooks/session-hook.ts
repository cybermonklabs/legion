/**
 * Session hook for the dispatch plugin.
 * Handles open-asks, dispatch-first, answers, and stop-open-asks.
 *
 * Origin: packages/claude-envoy/hooks/session-hook.ts
 * This is the dispatch plugin's own copy, adapted for the new package location.
 * The logic is identical to the envoy plugin's version; the import paths differ.
 */
import { appendFileSync, mkdirSync, readFileSync, rmSync } from "node:fs"
import { join } from "node:path"
import { isDeepStrictEqual } from "node:util"
import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import type { OpenAsksResponse } from "@legion/contracts"
import type { ActiveDispatchConfig } from "@legion/envoy-client/dispatch-config"
import { AnswerCut, DispatchClient } from "@legion/envoy-client/dispatch-http"
import { formatOpenAsksSummary, linkBaseOf } from "@legion/envoy-client/dispatch-execute"
import {
  dispatchFirstSkillFile,
  readDispatchFirstContext,
} from "@legion/envoy-client/dispatch-first"
import {
  sessionDirectory,
  writeAtomically,
} from "@legion/envoy-client/dispatch-session-directory"
import { offWithError } from "@legion/envoy-client/envoy-config"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import {
  hasFinalCommandOutcome,
  readSessionAnswers,
  recoverSessionAnswersSnapshot,
  SESSION_ANSWERS_DEADLINE_MS,
  SESSION_ANSWERS_MARKER,
  SESSION_ANSWERS_READ_TIMEOUT_MS,
  type SessionAnswersFilterable,
  type SessionAnswersSnapshot,
  sessionAnswersAfterTakes,
  sessionAnswersPrintedTargeted,
  sessionAnswersReadLineFailure,
  sessionAnswersSettled,
} from "@legion/envoy-client/session-answers"
import {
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
import {
  claudeProjectDirectory,
  configuredValue,
  pluginDataDirectory,
} from "../src/claude-session"

scrubProcessStreams()

const HOST = "claude" as const

function parseHookArguments(argv: readonly string[]): {
  readonly host: "claude" | "codex"
  readonly mode: string | undefined
  readonly modeArguments: readonly string[]
} {
  const at = argv.indexOf("--host")
  let host: "claude" | "codex" = "claude"
  let rest = argv
  if (at >= 0) {
    const named = argv[at + 1]
    if (named !== "claude" && named !== "codex") {
      throw new Error(`session-hook: --host takes claude or codex, not ${JSON.stringify(named)}`)
    }
    host = named
    rest = [...argv.slice(0, at), ...argv.slice(at + 2)]
  }
  const [mode, ...modeArguments] = rest
  return { host, mode, modeArguments }
}

const { mode } = parseHookArguments(process.argv.slice(2))

const OpenAsksInput = z.object({
  session_id: z.string().min(1),
  cwd: z.string().optional(),
  session_title: z.string().optional(),
})
const DispatchFirstInput = z.object({
  hook_event_name: z.enum(["SessionStart", "SubagentStart"]),
  session_id: z.string().optional(),
  cwd: z.string().optional(),
})
const AnswersInput = DispatchFirstInput.extend({ session_id: z.string().min(1) })

const ANSWERS_BY_MS = SESSION_ANSWERS_DEADLINE_MS
const ANSWERS_LEAST_WAIT_MS = 150
const HOOKS_USER_AGENT = "claude-code-dispatch-hooks/0.0.0"

function warnOnStderr(text: string): void {
  process.stderr.write(`dispatch: ${text}\n`)
}

const DISPATCH_HOST_LINE = "export DISPATCH_HOST=claude"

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

async function openAsks(raw: unknown): Promise<void> {
  const input = OpenAsksInput.parse(raw)
  const envFile = process.env["CLAUDE_ENV_FILE"]
  const chosen = sessionConfigFile(HOST, process.env)
  if (envFile) {
    appendOnce(envFile, DISPATCH_HOST_LINE)
    if (chosen.path !== null) {
      appendOnce(envFile, `export ENVOY_CONFIG_FILE=${singleQuoted(chosen.path)}`)
    }
  }

  const directory = claudeProjectDirectory(
    { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
    input.cwd ?? process.cwd(),
  )
  const { dispatch, warnings } = await sessionDispatchSettings(chosen, process.env, {
    cwd: directory,
    session: input.session_id,
  })
  for (const warning of warnings) process.stdout.write(`dispatch: ${warning}\n`)
  if (dispatch.enabled) {
    const read = await readOpenAsks(dispatch, input.session_id, directory)
    process.stdout.write(
      "snapshot" in read
        ? `Dispatch authored-ask summary:\n${formatOpenAsksSummary(read.snapshot, linkBaseOf(dispatch.publicUrl ?? dispatch.url), { asOf: read.asOf })}\n`
        : `Dispatch authored-ask summary unavailable: ${read.reason}\n`,
    )
  } else if (dispatch.error !== null) {
    process.stdout.write(`Dispatch authored-ask summary unavailable: ${dispatch.error}\n`)
  }
}

type OpenAsksRead =
  | { readonly snapshot: unknown; readonly asOf?: string | undefined }
  | { readonly reason: string }

function openAsksBoundMs(): number {
  const envMs = process.env["ENVOY_OPEN_ASKS_TIMEOUT_MS"]
  if (envMs !== undefined) {
    const parsed = Number(envMs)
    if (Number.isFinite(parsed) && parsed > 0) return parsed
  }
  return 15_000
}

async function readOpenAsks(
  dispatch: ActiveDispatchConfig,
  session: string,
  _directory: string,
): Promise<OpenAsksRead> {
  try {
    const cut = new AnswerCut()
    const snapshot = await new DispatchClient(dispatch.url, dispatch.credential, fetch, {
      deadlineMs: openAsksBoundMs(),
      userAgent: HOOKS_USER_AGENT,
    }).openAsks(session, undefined, cut)
    return { snapshot, asOf: cut.cut }
  } catch (error) {
    return { reason: messageFor(error) }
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
    const stateDirectory = sessionDirectory(process.env, input.session_id)
    const directory = claudeProjectDirectory(
      { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
      input.cwd ?? process.cwd(),
    )
    const { dispatch } = await sessionDispatchSettings(
      sessionConfigFile(HOST, process.env),
      process.env,
      { cwd: directory, session: input.session_id },
    )
    if (!dispatch.enabled) {
      if (dispatch.error !== null) {
        process.stderr.write(
          `dispatch: the turn-end stale-ask check has no Dispatch — ${dispatch.error}\n`,
        )
      }
      return
    }
    const read = await readOpenAsks(dispatch, input.session_id, directory)
    if ("reason" in read) {
      process.stderr.write(
        `dispatch: the turn-end stale-ask check sent no reminder — ${read.reason}\n`,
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
      `dispatch: the turn-end stale-ask check sent no reminder — ${messageFor(error)}\n`,
    )
  }
}

async function answers(text: string): Promise<never> {
  const began = performance.now()
  const by = Math.max(ANSWERS_BY_MS, began + ANSWERS_LEAST_WAIT_MS)
  try {
    const input = AnswersInput.parse(JSON.parse(text))
    const directory = claudeProjectDirectory(
      { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
      input.cwd ?? process.cwd(),
    )
    const file = sessionConfigFile(HOST, process.env)
    const { dispatch } = await sessionDispatchSettings(file, process.env, {
      cwd: directory,
      commands: "kept",
      session: input.session_id,
    })
    const read = await readSessionAnswers({
      session: input.session_id,
      dispatch,
      env: process.env,
      userAgent: HOOKS_USER_AGENT,
      includeSnapshot: true,
      deadlineMs: Math.max(0, Math.round(by - performance.now())),
    })
    if (read.notice !== undefined) process.stderr.write(`dispatch: ${read.notice}\n`)
    if (read.text !== undefined) {
      await Bun.write(
        Bun.stdout,
        JSON.stringify({
          hookSpecificOutput: {
            hookEventName: input.hook_event_name,
            additionalContext: read.text,
          },
        }),
      )
    }
    await Promise.race([
      sessionAnswersSettled(input.session_id),
      Bun.sleep(Math.max(0, Math.round(by + 50 - performance.now()))),
    ])
  } catch (error) {
    process.stderr.write(`dispatch: people's answers were not added — ${messageFor(error)}\n`)
  }
  process.exit(0)
}

// Main dispatch
if (
  mode !== "open-asks" &&
  mode !== "dispatch-first" &&
  mode !== "answers" &&
  mode !== "stop-open-asks"
) {
  throw new Error(
    `session-hook: unknown mode ${JSON.stringify(mode)}; hooks.json names open-asks, dispatch-first or answers at a session's start, and stop-open-asks at a turn's end`,
  )
}
const text = await Bun.stdin.text()
if (mode === "answers") await answers(text)
else if (mode === "dispatch-first") {
  await dispatchFirst(JSON.parse(text))
} else if (mode === "stop-open-asks") {
  await stopOpenAsks(text)
} else {
  await openAsks(JSON.parse(text))
}

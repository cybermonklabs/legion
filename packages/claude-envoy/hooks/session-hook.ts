// Separate SessionStart commands keep one result from crowding out another at Claude Code's
// 10,000-character limit.
//
// open-asks (every SessionStart: startup, resume, clear, compact, fork). Four jobs:
// 1. Name Claude Code as the `dispatch` command's host and hand on the session's envoy.json:
//    append `export DISPATCH_HOST=claude` and `export ENVOY_CONFIG_FILE='<path>'` (the file
//    Claude Code's rule picks, `$CLAUDE_CONFIG_DIR/envoy.json` when that is set) to
//    `CLAUDE_ENV_FILE`, which Claude Code sources into every later Bash command of the session,
//    each unless an earlier SessionStart already wrote that line there. The `dispatch` command
//    reads the file ENVOY_CONFIG_FILE names whenever DISPATCH_HOST is set. A subagent's Bash can
//    lack what that file holds (Claude Code issue 46696); the `dispatch` command it runs then
//    takes host `claude` from `CLAUDE_CODE_CHILD_SESSION=1` and reads `CLAUDE_CONFIG_DIR` itself.
//    The path is single-quoted (`singleQuoted`, whose doc gives what Claude Code's
//    PowerShell bridge reads of that form). The command reads the session id from `CLAUDE_CODE_SESSION_ID`, which
//    Claude Code sets fresh in each Bash command, so a `/clear` needs nothing more here.
// 2. For a Legion pane (`LEGION_STATE_DIR` set), write the pane's jj attribution overlay under
//    that directory and hand on the jj config chain it layers over: `export JJ_CONFIG='<chain>'`
//    in the same file, so every jj commit a Bash command of the session makes carries an
//    `Omp-Session: <id>` line, then a `Legion-Role: <role>` line for a pane whose `LEGION_ROLE`
//    names a role, and a `Dispatch: <KEY>` line too for a pane whose environment names an issue
//    key, scoped to the jj repository of that pane's workspace — which of the pane's variables
//    say so, and how, is `paneAttributionOptions` (`exportJjSessionAttribution`,
//    `@legion/pi-shared/jj-attribution`).
//    The hook writes it, not the claim boot: that boot is the MCP server Claude Code spawns as a
//    child, and a child cannot change its parent's environment. This line replaces an earlier one
//    rather than joining it: exactly one `export JJ_CONFIG=` stands however many times the hook
//    runs, since a resume or a compaction of the same session id runs it again over the file it
//    already wrote and the chain it resolves can differ, and two such lines in one sourced file
//    would leave which overlay wins to the order they were written in. A session that is no
//    Legion pane gets nothing, and an overlay that could not be written (no jj, or a jj that
//    never answers inside its 3 s) costs the session that one export and nothing else: a line an
//    earlier run of this same id wrote is left as it stands, since `CLAUDE_ENV_FILE` is
//    `<config>/session-env/<session id>/sessionstart-hook-<n>.sh` on the pinned Claude Code
//    2.1.311 — one file per session id, so a `/clear`, which gives the session a new id, gets a
//    new and empty one — and a line already there names this same session's own overlay, still on
//    disk and still correct.
// 3. Record the CURRENT session id for this Claude process so the channel
//    server, which keeps the id it was spawned with, can follow a `/clear`.
// 4. Put the session's open Dispatch asks into the model's context, after one `envoy: <warning>`
//    line for each file the read found and did not read (a checkout's `.opencode/envoy.json`,
//    naming its rename), as the other plugins' start notices and the `dispatch` command name it.
// Plain stdout becomes context; it always exits 0 so a Dispatch outage never
// blocks a session from starting.
//
// dispatch-first (every SessionStart, and SubagentStart): puts the dispatch-first skill into the
// model's context when Dispatch is configured for the project, as
// `hookSpecificOutput.additionalContext` under the event that ran it. A subagent runs the main
// conversation's `dispatch` command and starts with no SessionStart of its own. On resume and fork
// Claude Code adds the context only when the transcript does not already hold the same text, so a
// session that started with the skill keeps one copy, and one that started without it (opened
// before this plugin version, or before Dispatch was configured) gets it. A plugin installed
// without the skill file exits non-zero naming it, which Claude Code shows the user.
//
// answers (every SessionStart, and SubagentStart): puts what people wrote to the session in the
// last 72 hours into the model's context, as
// `hookSpecificOutput.additionalContext` under the event that ran it: `readSessionAnswers`' list,
// or its failure line naming why when a read failed and no list read before has an item to show,
// and nothing when Dispatch answered that it has no answers route (`source: "unavailable"`): the
// read's notice naming that Dispatch goes to stderr instead, one line per hook process.
// The session is the hook input's `session_id`, which at SubagentStart is the parent's, the
// session a subagent's `dispatch` command writes as.
// The hook prints by `ANSWERS_BY_MS` after its process started (bun's start-up included), or
// `ANSWERS_LEAST_WAIT_MS` after its code began when the start-up took longer, carrying the last
// list read, from `answers.json` in the session's Dispatch state directory, when Dispatch has not
// answered by then; it then gives a read still in flight `ANSWERS_SETTLE_MS` more to write that
// file for the next hook, and exits 0 whatever happened. Dispatch is resolved without running a
// `!` token command first (`commands: "kept"`). A fresh process has kept none, so when that
// resolution is off with an error the hook starts this bundle again, detached, in mode
// `answers-refresh` (never named by hooks.json), the session's detached reader
// (`./detached-reader`, which says why it runs outside the hook's process tree). It does the same
// when the resolution's credential is a trade of this machine's device login
// (`leavesReadToReader`), as the open-asks and stop-open-asks modes and Codex's session-start hook
// do. The reader resolves Dispatch with commands run, reads the list with a long deadline, which
// writes `answers.json`, and leaves what it read in
// `answers-refresh.json` beside it, with the Dispatch URL it targeted (`sessionDispatchUrl`, which
// runs no command), its failure line included when the command failed and the read's notice when
// it gave one. The hook carries that when
// it lands by the print deadline and names the Dispatch URL envoy.json names to the hook now, and
// otherwise the last list read from that URL (resolved the same way; a list another Dispatch
// answered never stands in) or the failure line. The command always runs to its end or its 10 s
// timeout inside `envoy-config`'s own run, which kills its process group and removes its
// temporary output, a refresh of the device login runs to its end (`endOnceWritten`), and the next
// hook carries the list it read. One reader runs per session at a time (`answers-refresh.lock`,
// holding its pid), so a burst of SubagentStart hooks runs the command, or trades the login, once;
// a reader started while envoy.json named another Dispatch answers no hook.
//
// stop-open-asks (every `Stop` of the main conversation, in Claude Code and, with `--host codex`,
// in Codex): the turn-end stale-ask check, the Claude Code and Codex host of the one Oh My Pi runs
// (`packages/pi-envoy/src/stale-asks-stop.ts`). It reads the asks the session authored that are
// still open (`GET /api/v1/asks/open?author_session=<session_id>`) and, where one is at least the
// threshold old (24 hours, or `ENVOY_STALE_ASK_HOURS` in hours, `0` turning the check off) and no
// reminder named it within that span, prints one `{"decision":"block","reason":<reminder>}`, which
// both hosts read as "continue this turn with this text". Which asks are due and what the
// reminder says are `@legion/envoy-client/stale-asks`'s; the time each ask was last named is in
// `stale-asks.json` of the session's Dispatch state directory, written before the block is
// printed. It resolves nothing, runs no `!` command and makes no request when the input's
// `stop_hook_active` says the host already continued this turn once (a continuation is never
// continued again), when the threshold is 0, and when that directory holds the marker a Legion
// pane's `ready_for_update` left (`../src/update-answered-marker`), whose pod is about to be
// replaced. Dispatch resolves as open-asks resolves it, so a `!` token command runs under
// envoy-config's own 10 s, and the read is bounded at `OPEN_ASKS_TIMEOUT_MS`. On the device-login
// route the reader reads the open asks (`./detached-reader`); with no result within that bound the
// hook sends no reminder at this turn's end, and the next turn's end reads again. Every failure is
// one `envoy:` line on stderr and an empty stdout, and the hook always exits 0.
//
// The name a person gave the session is recorded by a bundle of its own,
// `hooks/session-title-hook.ts`: it runs before every user prompt, with the prompt blocked on it,
// so it must not pay for this bundle's zod and Dispatch client. `open-asks` records it too, from
// the same `session_title` field, so a session starts under its name before its first prompt.

import { appendFileSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { isDeepStrictEqual } from "node:util"
import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import {
  type ActiveDispatchConfig,
  dispatchUrl as configuredDispatchUrl,
  dispatchSettings,
} from "@legion/envoy-client/dispatch-config"
import { formatOpenAsksSummary, linkBaseOf } from "@legion/envoy-client/dispatch-execute"
import {
  dispatchFirstSkillFile,
  readDispatchFirstContext,
} from "@legion/envoy-client/dispatch-first"
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory"
import { offWithError, readEnvoyConfig } from "@legion/envoy-client/envoy-config"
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
import { cachedGoalContext } from "@legion/pi-shared/goal-context"
import {
  exportJjSessionAttribution,
  paneAttributionOptions,
  userConfigChain,
} from "@legion/pi-shared/jj-attribution"
import { z } from "zod"
import { version as packageVersion } from "../package.json" with { type: "json" }
import { readClaudeGoal } from "../src/claude-goal"
import { claudeProjectDirectory, configuredValue, pluginDataDirectory } from "../src/claude-session"
import { launchedArchitectIssue } from "../src/legion-pane"
import { procStarted, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { recordChosenTitle } from "../src/session-state"
import { shorterInterval } from "../src/shorter-interval"
import { readTakenMessages } from "../src/taken-messages"
import { updateAnsweredMarked } from "../src/update-answered-marker"
import { readUserTurnState, userTurnStateFile } from "../src/user-turn-state"
import {
  awaitReader,
  DEVICE_LOGIN_READ,
  GOAL_READER_LOCK,
  GOAL_READER_OUTCOME,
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
import { goalPromptMarker } from "./goal-prompt"
import { parseHookArguments } from "./hook-arguments"
import {
  JJ_BASE_CHAIN_TIMEOUT_MS,
  JJ_BASE_CHAIN_TIMEOUT_VARIABLE,
  OPEN_ASKS_TIMEOUT_MS,
  OPEN_ASKS_TIMEOUT_VARIABLE,
} from "./open-asks-bounds"

// Every line this hook writes, the context Claude Code hands the model on stdout included, passes
// the scrub of the secrets it holds (`@legion/contracts/held-secrets`).
scrubProcessStreams()

/** What a Dispatch request of these hooks names them as: the program and the package's
 *  release. The MCP server and the `dispatch` command name themselves apart. */
const HOOKS_USER_AGENT = `claude-envoy-hooks/${packageVersion}`

const OpenAsksInput = z.object({
  session_id: z.string().min(1),
  cwd: z.string().optional(),
  session_title: z.string().optional(),
})
const DispatchFirstInput = z.object({
  hook_event_name: z.enum(["SessionStart", "SubagentStart"]),
  cwd: z.string().optional(),
})
// session_id first, as the schema always had it, so a ZodError lists its issues in the same order.
const AnswersInput = z.object({ session_id: z.string().min(1), ...DispatchFirstInput.shape })
const GoalInput = AnswersInput.extend({
  hook_event_name: z.enum(["SessionStart", "UserPromptSubmit"]),
})

/** When the answers hook prints, in ms after its process started: the per-request deadline, with
 *  bun's start-up and Dispatch's resolution inside it, so the session waits no longer on it than a
 *  model request on Oh My Pi waits on the same read. */
const ANSWERS_BY_MS = SESSION_ANSWERS_DEADLINE_MS
/** The least the hook waits on Dispatch once its own code runs, whatever the start-up spent:
 *  Claude Code starts every hook beside itself, so on a loaded host bun's start-up alone can pass
 *  `ANSWERS_BY_MS`, and a budget already spent would carry the failure line or a stale list while
 *  Dispatch answers at once. A read that answers in this time is carried; one that does not costs
 *  the session at most this much past the start-up. */
const ANSWERS_LEAST_WAIT_MS = 150
const ANSWERS_SETTLE_MS = 50
/**
 * The host whose envoy.json this hook reads, and its mode and the mode's own arguments, from
 * `<mode> [arguments…] [--host <claude|codex>]`. Claude Code's hooks.json names no host, so it is
 * `claude`; the Codex plugin's names `--host codex`, so a Codex session reads the same envoy.json
 * its MCP server and its other hook read (`sessionConfigFile`), and not `$CLAUDE_CONFIG_DIR`'s.
 */
const { host: HOST, mode, modeArguments } = parseHookArguments(process.argv.slice(2))

/** How long the reader waits on its read: past the read's own 10 s timeout, which ends it. */
const REFRESH_READ_MS = 12_000
/** Tests only: the file the answers hook writes its own timing to, `{ began, printed, ended }` in
 *  ms after its process started (when its code began, when it printed or found nothing to print,
 *  and when it exits), `deadline`, the print deadline it applied, and `waits`, each wait it armed
 *  on the way (`armedWait`), so a test holds the hook to its deadline by what the hook did rather
 *  than by the time bun's start-up or the host's scheduling took; and `refresher`, the refresher it
 *  started (null when it started none), so a test waits on that process's end rather than on a
 *  scan of every process on the machine. The hook writes the file whole (`writeAtomically`) as
 *  soon as it started a refresher, naming it, so a test that ended the hook before it exited
 *  still knows that refresher, and again as it exits.
 *  Unset, as Claude Code runs it, the hook writes nothing and records nothing. */
const ANSWERS_TIMING_FILE = "ENVOY_ANSWERS_TIMING_FILE"
/** The refresher this hook process started, for `ANSWERS_TIMING_FILE`: its pid, and when it
 *  started (`procStarted`), which a later process given the same pid does not share, or null where
 *  /proc does not give it at once; null when it started none. */
let startedRefresher: { readonly pid: number; readonly started: string | null } | null = null
/** Each wait the answers hook armed, for `ANSWERS_TIMING_FILE`: a look at the refresher's outcome,
 *  the Dispatch read, or the read left in flight after printing; when it armed it (ms after the
 *  process started), for how long, and the time it was armed against (`limit`). */
const armedWaits: {
  readonly kind: "refresher" | "read" | "settle"
  readonly at: number
  readonly ms: number
  readonly limit: number
}[] = []

/** How long a wait of `kind` armed at `at` (a `performance.now()` reading, now by default) lasts:
 *  until `limit`, another such reading, in whole ms because the failure line names the wait, at
 *  most `capMs` and at least `leastMs`. Recorded for `ANSWERS_TIMING_FILE`. */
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
  } catch {
    // The tests' seam only: a path it cannot write never changes what the hook printed or its exit.
  }
}

/** Names the refresher `pid` in `ANSWERS_TIMING_FILE` at once, when that is set: right after its
 *  spawn, while it can be no other process's pid. Its start comes from `/proc/<pid>/stat` alone (a
 *  1 to 3 ms read), never `ps`, which can take seconds (procps `ps -p` reads every process: 0.76 to
 *  0.98 s unloaded on the dev box, up to 8.2 s under load), time no part of the hook's deadline
 *  is for. With no /proc the start is null, and the test tells the refresher's end by its pid. */
function nameRefresher(pid: number): void {
  if (process.env[ANSWERS_TIMING_FILE] === undefined) return
  startedRefresher = { pid, started: procStarted(pid) ?? null }
  writeAnswersTiming({})
}

const DISPATCH_HOST_LINE = "export DISPATCH_HOST=claude"
/** What an overlay export line starts with: the one line of the env file this hook replaces
 *  rather than adds to. */
const JJ_CONFIG_EXPORT = "export JJ_CONFIG="

/** `value` as a single-quoted shell word: Claude Code sources this file before every bash command
 *  of the session, so a path or a config chain holding a space, a quote or a `$` must reach the
 *  shell as one word. A single quote inside the value ends the quoting, is passed as an escaped
 *  quote of its own, and opens it again. Claude Code's PowerShell bridge reads the single-quoted
 *  form of a value holding no quote; the `'\''` escape is POSIX `sh`'s, and that bridge's value
 *  grammar, read on the pinned 2.1.311, does not take it, so a line carrying one is no line the
 *  bridge can read — which costs the whole file there, and costs a Legion pane nothing, since
 *  Legion panes are not on Windows. */
function singleQuoted(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`
}

/** What the env file holds, and "" when it does not exist yet: Claude Code names the file before
 *  any hook has written it. */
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

/** Appends `line` to the env file, once: every SessionStart of the session runs this. */
function appendOnce(envFile: string, line: string): void {
  const written = envFileText(envFile)
  if (written.split("\n").includes(line)) return
  appendLine(envFile, written, line)
}

/** Writes `line` to the env file as the only line starting with `prefix`, replacing an earlier
 *  one in its place and appending when there is none: a resume or a compaction of the same
 *  session id runs the hook again over the file it already wrote, and the chain it resolves can
 *  differ, where two `export JJ_CONFIG=` lines in one sourced file would leave which overlay wins
 *  to the order they were written in. Every other line keeps its text and its place.
 *  A replacement is written through a temporary file and a rename, so a process that dies
 *  mid-write leaves the shell the whole old file, never a truncated one; with no earlier line it
 *  appends, as `appendOnce` does (`appendLine`), rather than rewriting what another hook may be
 *  appending to. */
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

async function openAsks(raw: unknown): Promise<void> {
  const input = OpenAsksInput.parse(raw)
  const envFile = process.env["CLAUDE_ENV_FILE"]
  const chosen = sessionConfigFile(HOST, process.env)
  if (envFile) {
    appendOnce(envFile, DISPATCH_HOST_LINE)
    if (chosen.path !== null) {
      appendOnce(envFile, `export ENVOY_CONFIG_FILE=${singleQuoted(chosen.path)}`)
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
        // An overlay that could not be written leaves the file as it is: no line written, and
        // none removed. `CLAUDE_ENV_FILE` is
        // `<config>/session-env/<session id>/sessionstart-hook-<n>.sh` on the pinned Claude Code
        // 2.1.311, so the file belongs to this session id alone: an `export JJ_CONFIG=` line
        // already in it was written by an earlier run of this same id — a resume or a compaction
        // — and names this same session's own overlay, still on disk and still correct. Removing
        // it after a jj that did not answer would leave the session with no trailer, where keeping
        // it leaves the session the trailers it already had.
        if (chain !== undefined) {
          replaceOnce(envFile, JJ_CONFIG_EXPORT, `${JJ_CONFIG_EXPORT}${singleQuoted(chain)}`)
        }
      } catch (error) {
        // The overlay writer swallows its own failures, but replacing a line writes a temporary
        // file beside the env file, which needs its directory writable where appending
        // above did not: attribution must cost the session neither its exports nor its summary.
        process.stderr.write(`envoy: could not export the jj attribution — ${messageFor(error)}\n`)
      }
    }
  }
  const pluginData = process.env["CLAUDE_PLUGIN_DATA"]
  if (pluginData !== undefined && pluginData.trim().length > 0) {
    try {
      await writeSessionHandoff(sessionHandoffFile(pluginData, process.ppid), input.session_id)
    } catch (error) {
      process.stderr.write(`envoy: could not record the session id — ${messageFor(error)}\n`)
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
  const { dispatch, warnings, missing } = await sessionDispatchSettings(chosen, process.env, {
    cwd: directory,
    session: input.session_id,
  })
  for (const warning of warnings) process.stdout.write(`envoy: ${warning}\n`)
  if (dispatch.enabled) {
    const read = await openAsksRead(dispatch, input.session_id, directory)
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
    // The missing file is why Dispatch is off, and that notice names the OpenCode-era file this
    // machine still holds: say so and what to do. Off for any other reason says nothing.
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
  if (!(await sessionDispatchSettings(chosen, process.env, { cwd: directory })).dispatch.enabled) {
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

const GOAL_HOOK_BUDGET_MS = 18_000

async function readHookGoal(
  session: string,
  cwd: string | undefined,
  issue: string | undefined,
): Promise<{ readonly text: string; readonly stale: boolean } | undefined> {
  const directory = claudeProjectDirectory(
    { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
    cwd ?? process.cwd(),
  )
  const file = sessionConfigFile(HOST, process.env)
  const deadline = performance.timeOrigin + GOAL_HOOK_BUDGET_MS
  const { dispatch } = await sessionDispatchSettings(file, process.env, {
    cwd: directory,
    commands: "kept",
    session,
  })
  if (dispatch.enabled && !leavesReadToReader(dispatch)) {
    return readClaudeGoal(dispatch, session, HOOKS_USER_AGENT, issue)
  }
  // The reader, not a cancellable hook, may refresh the device login.
  const url = dispatch.enabled
    ? dispatch.url
    : dispatch.error === null
      ? undefined
      : await sessionDispatchUrl(file, process.env, { cwd: directory })
  if (url === undefined) return undefined
  const waited = await awaitReader({
    entry: Bun.main,
    session,
    cwd: directory,
    host: HOST,
    leaveTree: dispatch.enabled,
    dispatchUrl: url,
    since: performance.timeOrigin,
    by: deadline - performance.timeOrigin,
    what: "the Dispatch goal context read",
    goalDeadline: deadline,
  })
  const failure = "reason" in waited ? waited.reason : (waited.outcome.reason ?? undefined)
  if (failure === undefined && "outcome" in waited && waited.outcome.text !== null) {
    return { text: waited.outcome.text, stale: waited.outcome.goal_stale ?? false }
  }
  if (failure === undefined) return undefined
  const context = cachedGoalContext({
    server: url,
    sessionId: session,
    ...(issue === undefined ? {} : { issue }),
    failure,
  })
  if (context === undefined) warnOnStderr(failure)
  return context
}

async function addGoalContext(text: string): Promise<void> {
  if (HOST !== "claude") return
  try {
    const parsed = GoalInput.safeParse(JSON.parse(text))
    if (!parsed.success) return
    const { session_id: session, cwd, hook_event_name: event } = parsed.data
    const issue = await launchedArchitectIssue(process.env, session)
    if (event === "UserPromptSubmit" && issue === undefined) return
    const context = await readHookGoal(session, cwd, issue)
    if (issue !== undefined) {
      const marker = goalPromptMarker(session)
      if (context?.stale === false) {
        rmSync(marker, { force: true })
      } else if (event === "SessionStart") {
        mkdirSync(dirname(marker), { recursive: true, mode: 0o700 })
        writeFileSync(marker, "", { mode: 0o600 })
      }
    }
    if (context !== undefined) {
      process.stdout.write(
        JSON.stringify({
          hookSpecificOutput: { hookEventName: event, additionalContext: context.text },
        }),
      )
    }
  } catch (error) {
    warnOnStderr(`Dispatch goal context was not added — ${messageFor(error)}`)
  }
}

/** An `envoy:` line on stderr: what a hook says of a variable it refused. */
function warnOnStderr(text: string): void {
  process.stderr.write(`envoy: ${text}\n`)
}

/** The `Stop` input of Claude Code and Codex, read loosely: the session, its directory, and
 *  whether the host already continued this turn once. Both send more (`hook_event_name`,
 *  `transcript_path`, `last_assistant_message`, and Codex's `turn_id` and `model`), which this
 *  mode does not read, and a `cwd` that is no string reads as none. */
const StopInput = z.object({
  session_id: z.string().min(1),
  cwd: z.string().optional().catch(undefined),
  stop_hook_active: z.unknown(),
})

/** The stop-open-asks mode, the turn-end stale-ask check: prints the one block that continues the
 *  turn with the reminder of the session's old open asks, or nothing. It never throws: a failure
 *  is one `envoy:` line on stderr, with nothing on stdout. */
async function stopOpenAsks(text: string): Promise<void> {
  try {
    const input = StopInput.parse(JSON.parse(text))
    // The host already continued this turn once, for this hook or another: a continuation is
    // never continued again, so a session cannot loop on its own reminders.
    if (input.stop_hook_active === true) return
    const thresholdSeconds = staleAskThresholdSeconds(process.env)
    if (thresholdSeconds === 0) return
    if (HOST === "claude" && (await launchedArchitectIssue(process.env, input.session_id))) return
    const stateDirectory = sessionDirectory(process.env, input.session_id)
    // A Legion pane whose `ready_for_update` answered waits for its pod to be replaced: what a
    // continued turn did would go with the pod, and the daemon would see no turn end.
    if (updateAnsweredMarked(stateDirectory)) return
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
          `envoy: the turn-end stale-ask check has no Dispatch — ${dispatch.error}\n`,
        )
      }
      return
    }
    const read = await openAsksRead(dispatch, input.session_id, directory)
    // No snapshot in time sends no reminder at this turn's end: an older one could name an ask a
    // person has since answered, and the next turn's end reads again.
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
    // The stamps land before the reminder is printed, and a ledger that cannot be written
    // continues no turn: with no stamp kept, the end of every turn would name the same asks again.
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

/** How long the open-asks and stop-open-asks hooks wait on their read of the open asks, their own
 *  or the reader's: `OPEN_ASKS_TIMEOUT_MS`, or the shorter bound `OPEN_ASKS_TIMEOUT_VARIABLE`
 *  names. */
function openAsksBoundMs(): number {
  return shorterInterval(
    process.env,
    OPEN_ASKS_TIMEOUT_VARIABLE,
    OPEN_ASKS_TIMEOUT_MS,
    warnOnStderr,
  )
}

/** The session's open asks for a hook of this bundle: read in its own process, or by the reader
 *  where the read's credential is a trade of this machine's device login (`leavesReadToReader`),
 *  within the read's bound either way. `cwd` is the project directory the reader resolves
 *  Dispatch in. */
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

/** Waits until `by` for what the session's reader reads in this hook's place (`awaitReader`),
 *  starting one unless one runs: through the starter where the read trades the device login
 *  (`left.deviceLogin`), directly otherwise, as nothing a kill could cut is traded then.
 *  `startedAt` is when this process started (epoch ms): an outcome from before then is not this
 *  hook's. The hook carries an outcome only when the Dispatch URL its reader targeted is
 *  `left.url`, the one envoy.json names to this hook, a failed token command's error included;
 *  any other is a reader started while envoy.json named another, and the hook carries none of
 *  it: a hook after the reader this one started carries the list of the Dispatch named now.
 *  `left.what` names what the reader does in this hook's place, for the reason the hook gives
 *  when it lands by no deadline. */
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
  // A refresher that kept no reason of its own wrote a cached list's failure on its read line,
  // which renders that line again.
  const reason =
    outcome.reason ?? (text === undefined ? undefined : sessionAnswersReadLineFailure(text))
  // A failure line or no text holds no item; a refresher that keeps the source of a list it
  // printed writes it beside every list (null only beside a failure line).
  if (outcome.snapshot !== undefined || text?.startsWith(SESSION_ANSWERS_MARKER) !== true) {
    return { text, notice, snapshot: outcome.snapshot ?? undefined, reason }
  }
  // A refresher that kept the list's words alone. Carry them only where this session's local
  // cache re-renders that whole list exactly, so its takes can gate it.
  const snapshot = recoverSessionAnswersSnapshot(text, {
    session,
    url: left.url,
    env: process.env,
    reason,
  })
  if (snapshot !== undefined) return { text, notice, snapshot, reason }
  return {
    reason:
      "the refresher's list came from an earlier release and could not be checked against this session's takes",
  }
}

/** Read takes after the answers read: a take written while Dispatch answered already counts.
 *  Only the markers of targeted messages the list prints (`sessionAnswersPrintedTargeted`)
 *  whose item shows no command ended (`hasFinalCommandOutcome`) are read: such an outcome counts
 *  as taken under either release (`sessionAnswerTaken`), and older servers and lists without
 *  such messages do no additional filesystem work. An item the cap or the window left out is
 *  never left out by `sessionAnswersAfterTakes` either, so its marker, even an unreadable one,
 *  decides nothing and is not read. */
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
    const [markers, legacy] = await Promise.all([
      readTakenMessages(directory, session, candidates),
      readUserTurnState(userTurnStateFile(directory, session)),
    ])
    taken = markers
    for (const row of legacy.rows) taken.add(row.message_id)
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
  // What the reader reads in this hook's place, if anything: the Dispatch URL its outcome must
  // name, and what the hook's reason calls that read when it lands by no deadline.
  let left:
    | { readonly url: string; readonly what: string; readonly deviceLogin: boolean }
    | undefined
  if (dispatch.enabled) {
    if (leavesReadToReader(dispatch)) {
      left = { url: dispatch.url, what: DEVICE_LOGIN_READ, deviceLogin: true }
    }
  } else if (dispatch.error !== null) {
    // The configured URL alone, no command run. With none (envoy.json unreadable, Dispatch off or
    // no URL), no token command can name one either: the hook starts no reader and carries the
    // failure line naming why, never a list read for some URL.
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
    // The read itself always gets the least wait, so a start-up and a resolution that spent the
    // budget on a loaded host never cost a list Dispatch answers at once.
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
    const directory = claudeProjectDirectory(
      { CLAUDE_PROJECT_DIR: process.env["CLAUDE_PROJECT_DIR"] },
      input.cwd ?? process.cwd(),
    )
    const { text: message, notice } = await answersMessage(
      input.session_id,
      directory,
      startedAt,
      by,
    )
    // Never to the model: a Dispatch with no answers route is the operator's to know of.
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
      sessionAnswersSettled(input.session_id),
      Bun.sleep(armedWait("settle", by + ANSWERS_SETTLE_MS)),
    ])
  } catch (error) {
    process.stderr.write(`envoy: people's answers were not added — ${messageFor(error)}\n`)
  }
  writeAnswersTiming({ began, printed, ended: performance.now(), deadline: by })
  // Exits rather than returns: a read still running would hold the process open.
  process.exit(0)
}

/** The reader's read of the session's open asks, under the bound its read of the answers list has,
 *  stamped with when it began, so that no hook started after then takes it. */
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

/** The answers-refresh mode, the session's detached reader (`./detached-reader`): resolves
 *  Dispatch with `!` commands run, reads the session's list (which writes `answers.json`) and, on
 *  the device-login route, its open asks, and writes what it read, and for which Dispatch URL, to
 *  `answers-refresh.json` for the hooks waiting on it. A second reader for the session exits at
 *  once. Nothing reads its output. Every path ends through `endOnceWritten`, a failed write of the
 *  outcome included, since its trade may still hold the device-login lock. */
async function refreshSessionContext(
  session: string,
  cwd: string,
  goalDeadline?: number,
): Promise<void> {
  const goal = goalDeadline !== undefined
  if (goal && HOST !== "claude") return
  // A SIGTERM while the trade holds the device-login lock is put off until the lock is let go,
  // which `endOnceWritten` then exits on: neither host is known to send one, but the login is
  // what a kill there would spend.
  process.on("SIGTERM", () => {
    if (!holdsDeviceLoginLock()) process.exit(143)
  })
  try {
    const directory = sessionDirectory(process.env, session)
    mkdirSync(directory, { recursive: true, mode: 0o700 })
    const lock = join(directory, goal ? GOAL_READER_LOCK : READER_LOCK)
    if (takeReaderLock(lock)) {
      try {
        const file = sessionConfigFile(HOST, process.env)
        if (goalDeadline !== undefined) {
          if (file.path === null) return
          const config = await readEnvoyConfig(file.path, process.env, { cwd })
          const dispatch = await dispatchSettings(process.env, config, { session })
          const issue = await launchedArchitectIssue(process.env, session)
          const started = performance.timeOrigin + performance.now()
          const remaining = Math.floor(goalDeadline - started)
          const reason =
            remaining <= 0
              ? "the Dispatch goal context read reached its deadline"
              : dispatch.enabled
                ? undefined
                : (dispatch.error ?? undefined)
          const context =
            remaining > 0 && dispatch.enabled
              ? await readClaudeGoal(
                  dispatch,
                  session,
                  HOOKS_USER_AGENT,
                  issue,
                  AbortSignal.timeout(remaining),
                )
              : undefined
          const outcome: ReaderOutcome = {
            finished_at: Date.now(),
            goal_started_at: started,
            dispatch_url: dispatch.enabled
              ? dispatch.url
              : ((await configuredDispatchUrl(process.env, config)) ?? null),
            text: context?.text ?? null,
            goal_stale: context?.stale,
            reason,
          }
          writeAtomically(join(directory, GOAL_READER_OUTCOME), JSON.stringify(outcome))
          return
        }
        // The URL this reader targets, resolved as the hook resolves the one it compares with and
        // before any command runs: when envoy.json moved on since the hook started this reader,
        // no hook carries what it read, and when the token command fails, the hook for the same
        // URL carries this reader's failure line naming why.
        const dispatchUrl = (await sessionDispatchUrl(file, process.env, { cwd })) ?? null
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
    process.stderr.write(`envoy: ${mode}: ${messageFor(error)}\n`)
  } finally {
    await endOnceWritten()
  }
}

if (mode === "answers-refresh" || mode === "goal-refresh") {
  const [session, cwd, limit] = modeArguments
  if (session === undefined || cwd === undefined) {
    throw new Error(`session-hook: ${mode} takes a session id and a directory`)
  }
  const deadline = mode === "goal-refresh" ? Number(limit) : undefined
  if (deadline !== undefined && !Number.isFinite(deadline))
    throw new Error("session-hook: goal-refresh requires an absolute deadline")
  await refreshSessionContext(session, cwd, deadline)
} else {
  if (
    mode !== "open-asks" &&
    mode !== "dispatch-first" &&
    mode !== "answers" &&
    mode !== "goal-context" &&
    mode !== "stop-open-asks"
  ) {
    throw new Error(
      `session-hook: unknown mode ${JSON.stringify(mode)}; expected open-asks, dispatch-first, answers, goal-context or stop-open-asks`,
    )
  }
  const text = await Bun.stdin.text()
  if (mode === "answers") await answers(text)
  if (mode === "dispatch-first") {
    await dispatchFirst(JSON.parse(text))
  } else {
    if (mode === "stop-open-asks") await stopOpenAsks(text)
    else if (mode === "goal-context") await addGoalContext(text)
    else await openAsks(JSON.parse(text))
    // A broker trade of another identity may still be pending once their output is out, and the
    // exit cuts it: only a device-login trade must not be cut, and the reader makes those.
    await endOnceWritten()
  }
}

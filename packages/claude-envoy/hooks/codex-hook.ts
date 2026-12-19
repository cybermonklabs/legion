// The Codex CLI's `SessionStart` and `SessionEnd` hooks for the Envoy plugin:
// `codex/hooks/hooks.json` runs `dist/codex-hook.js session-start` at a session's first prompt and
// again after `/new`, and `dist/codex-hook.js session-end` when Codex unloads a thread.
//
// At SessionStart it records the thread, where the plugin's MCP
// servers read it (`../src/codex/codex-session-record`): they are that process's children too, but
// Codex hands them no session id. For a session in a process of its own it also writes
// (`sessions/<pid>/session-id`), so the server that owns the process's session
// (`../src/codex/codex-owner`) follows `/new` to the new id the way it follows a Claude Code
// `/clear`. Then it tells the model this session's open Dispatch asks and how to run `dispatch`
// here, as plain output, which Codex adds to the model's context (measured on 0.154.0). The
// dispatch-first skill and the answers list come from `dist/session-hook.js`, which
// `codex/hooks/hooks.json` runs beside this. At SessionEnd it leaves the session's ended marker.
// It always exits 0: a session must start without Envoy.

import { rm } from "node:fs/promises"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { formatOpenAsksSummary } from "@legion/envoy-client/dispatch-execute"
import { AnswerCut, DispatchClient } from "@legion/envoy-client/dispatch-http"
import { commandTimeoutMs } from "@legion/envoy-client/envoy-config"
import { messageFor } from "@legion/envoy-client/errors"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"
import { z } from "zod"
import { version as codexPackageVersion } from "../codex/package.json" with { type: "json" }
import { pluginDataDirectory } from "../src/claude-session"
import { acceptingCodexOwner, codexServersDirectory, deadlineProbe } from "../src/codex/codex-owner"
import { PS_TIMEOUT_MS, processStarted } from "../src/codex/codex-process-reads"
import {
  type CodexSessionRecord,
  codexEndedFile,
  codexExecutable,
  codexHome,
  codexProcessId,
  codexSessionRecordFile,
  HOOK_WRITES_MS,
  hookDeadline,
  markSessionEnded,
  markSharedCodexThreadEnded,
  pruneCodexSessionRecords,
  readCodexSessionRecord,
  recordOfProcess,
  SESSION_END_HOOK_TIMEOUT_MS,
  SESSION_START_HOOK_TIMEOUT_MS,
  sharedAppServer,
  sharedCodexRecordFile,
  timeLeft,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { codexStandbyLogFile, spawnCodexEnvoyStandby } from "../src/codex/codex-standby"
import { threadIdShape } from "../src/codex/codex-thread-id"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"

/** How long the open-asks read may take before the summary says it is unavailable. */
const OPEN_ASKS_TIMEOUT_MS = 3_000

/** Limit gate acquisition so the hook can report failure before Codex's 20-second timeout. */
const SHARED_RECORD_TIMEOUT_MS = 3_000

/** What `SessionStart`'s reads of the codex process leave for the steps after them at their
 *  least: the record's writes, the shared record's gate and the open-asks read. */
const AFTER_READS_MS = HOOK_WRITES_MS + SHARED_RECORD_TIMEOUT_MS + OPEN_ASKS_TIMEOUT_MS

/** What every Dispatch request of this hook names it as: the program and the release of the
 *  package a Codex session runs (`codex/package.json`), as Claude Code's session hooks name
 *  themselves `claude-envoy-hooks/<version>`. The Codex MCP server names itself apart. */
const CODEX_HOOKS_USER_AGENT = `codex-envoy-hooks/${codexPackageVersion}`

const SessionStartInput = z.object({
  session_id: z.string().min(1),
  transcript_path: z.string().nullable().optional(),
  cwd: z.string().min(1),
  source: z.string().nullable().optional(),
})

export const CODEX_DISPATCH_NOTE =
  "This Codex session reaches Dispatch through the `dispatch` tool of the `envoy` MCP server, not a shell command: Codex puts no plugin command on the shell's PATH, and its sandbox keeps shell commands off the network. Wherever a skill shows `dispatch <command> <flags>`, call the `dispatch` tool with `args` set to the words after `dispatch`, as a list, and `stdin` set to what the command would read on standard input (a here-document's text). It runs the same command, as this session, and answers with what the command prints and its exit code."

const NO_TRANSCRIPT_NOTE =
  "This Codex session keeps no transcript (a fork such as /side or /btw, or an ephemeral session), so the Envoy plugin does not register it with Envoy: it receives no Envoy messages and does not show on Dispatch's Agents page. Its `dispatch` tool works, acting as this session."

const SessionEndInput = z.object({ session_id: z.string().min(1) })

/**
 * `SessionEnd`, which Codex runs when it unloads a thread (`thread_unload_delay`, 60 s by default,
 * after the thread is idle with no subscriber) or at exit, and stops after 3 s whatever timeout the
 * hook asks for. It leaves the ended marker of the session the record names, and only then:
 *
 * - In a process of its own, the marker is the process's, so the server delivers nothing more to
 *   the session until the next `SessionStart` names the session that follows.
 * - In a shared app server, each thread has its own record and immutable generation-addressed
 *   markers. A delayed end cannot overwrite a resumed load's end, and publishing that load
 *   cannot remove an end its hook has already captured.
 *
 * It writes a file of its own and never the record, which a `SessionStart` may be writing at that
 * moment. The end of a fork leaves nothing.
 */
async function sessionEnd(raw: unknown): Promise<void> {
  const input = SessionEndInput.parse(raw)
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (pluginData === undefined) return
  const pid = codexProcessId()
  // The session's record is the process's own file or, in a shared app server, its thread's, and
  // each names the start of the process that wrote it. So the start alone tells which is this
  // process's, and the hook's one read of the codex process, its start, gets all that Codex's
  // timeout leaves, less the marker's write, and never less than `PS_TIMEOUT_MS`. A slow start of
  // Bun's own can leave less; the read may then run past this hook's deadline, and Codex's kill at
  // its 3 s is the bound that holds. One read of `PS_TIMEOUT_MS` and the marker's write end before
  // two such reads would, so an end that two reads of that bound would have marked is marked.
  const deadline = hookDeadline(SESSION_END_HOOK_TIMEOUT_MS)
  const files = [
    { file: codexSessionRecordFile(pluginData, pid), shared: false },
    ...(threadIdShape(input.session_id)
      ? [{ file: sharedCodexRecordFile(pluginData, pid, input.session_id), shared: true }]
      : []),
  ]
  const records: { file: string; shared: boolean; record: CodexSessionRecord }[] = []
  for (const { file, shared } of files) {
    const record = await readCodexSessionRecord(file)
    if (record?.session_id === input.session_id) records.push({ file, shared, record })
  }
  if (records.length === 0) return
  let failure = ""
  const readMs = Math.max(PS_TIMEOUT_MS, timeLeft(deadline) - HOOK_WRITES_MS)
  const started = processStarted(pid, readMs, (why) => {
    failure = why
  })
  if (started === undefined) {
    process.stderr.write(
      `envoy: the end of session ${input.session_id} was not marked, because the start of codex process ${pid} cannot be read (${failure})\n`,
    )
    return
  }
  for (const { file, shared, record } of records) {
    if (!recordOfProcess(record, started)) continue
    if (shared) {
      if (record.generation !== undefined) await markSharedCodexThreadEnded(file, record.generation)
    } else await markSessionEnded(pluginData, pid, input.session_id)
  }
}

async function sessionStart(raw: unknown): Promise<void> {
  const input = SessionStartInput.parse(raw)
  // Codex ends this hook at its timeout and then drops everything it printed, so every step gets
  // what that leaves: the reads of the codex process leave the steps after them their whole time
  // (`AFTER_READS_MS`), the token command runs only while its own bound still fits, and the open
  // asks read gets what is left.
  const deadline = hookDeadline(SESSION_START_HOOK_TIMEOUT_MS)
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (pluginData === undefined) {
    process.stderr.write("envoy: PLUGIN_DATA is unset, so this session's id was not recorded\n")
  } else {
    const pid = codexProcessId()
    try {
      await pruneCodexSessionRecords(pluginData)
    } catch (error) {
      process.stderr.write(`envoy: could not prune old session records — ${messageFor(error)}\n`)
    }
    try {
      const readMs = (): number => timeLeft(deadline) - AFTER_READS_MS
      let failure = ""
      const started = processStarted(pid, readMs(), (why) => {
        failure = why
      })
      if (input.transcript_path === null || input.transcript_path === undefined) {
        // A fork (`/side`, `/btw`) or an ephemeral session (`codex exec --ephemeral`): it keeps no
        // transcript, recording a fork would move its session's registration to it, and Codex
        // refuses `codex queue` for an ephemeral thread, so nothing could reach it.
        process.stdout.write(`${NO_TRANSCRIPT_NOTE}\n\n`)
      } else if (started === undefined) {
        process.stderr.write(
          `envoy: this session was not recorded, because the start of codex process ${pid} cannot be read (${failure}); it gets no Envoy messages\n`,
        )
      } else {
        const record = {
          codex_executable: codexExecutable(pid) ?? null,
          codex_home: codexHome(process.env),
          codex_started: started,
          cwd: input.cwd,
          session_id: input.session_id,
          source: input.source ?? null,
          transcript_path: input.transcript_path,
        }
        let argsFailure = ""
        const shared = sharedAppServer(pid, readMs(), (why) => {
          argsFailure = why
        })
        if (argsFailure !== "") {
          // Unread arguments cannot tell a process of its own from a shared app server, whose
          // owner reads only its threads' records: either record could be the wrong one.
          process.stderr.write(
            `envoy: this session was not recorded, because the arguments of codex process ${pid} cannot be read (${argsFailure}); it gets no Envoy messages\n`,
          )
        } else if (shared) {
          const signal = AbortSignal.timeout(SHARED_RECORD_TIMEOUT_MS)
          let recorded = false
          try {
            await writeSharedCodexRecord(
              sharedCodexRecordFile(pluginData, pid, input.session_id),
              { ...record, generation: crypto.randomUUID() },
              signal,
            )
            recorded = true
          } catch (error) {
            if (
              !signal.aborted ||
              (error !== signal.reason &&
                !(
                  error instanceof Error &&
                  error.name === "AbortError" &&
                  error.cause === signal.reason
                ))
            )
              throw error
            process.stderr.write(
              `envoy: this thread was not recorded because the shared-record gate was not acquired within ${SHARED_RECORD_TIMEOUT_MS} ms. It gets no Envoy messages.\n`,
            )
          }
          // Codex can leave its MCP subprocess lazy for a new thread even after its first
          // prompt. A trusted hook can start the owner when no existing MCP process can.
          // The owner check reads each owner's start inside this hook's time: a start read in the
          // background would end after the hook exits, and an owner whose pid another process
          // reused would then pass for a live one.
          const servers = codexServersDirectory(pluginData, pid)
          if (
            recorded &&
            (await acceptingCodexOwner(servers, deadlineProbe(readMs))) === undefined
          ) {
            const bundle = join(dirname(fileURLToPath(import.meta.url)), "envoy-channel.js")
            const child = spawnCodexEnvoyStandby(
              bundle,
              pid,
              started,
              codexStandbyLogFile(servers),
              pluginData,
            )
            child.once("error", (error) => {
              process.stderr.write(
                `envoy: could not start the Codex Envoy standby — ${messageFor(error)}\n`,
              )
            })
          }
        } else {
          // Remove the old marker first so no watcher sees the new record beside that marker.
          await rm(codexEndedFile(pluginData, pid, input.session_id), { force: true })
          await writeCodexSessionRecord(codexSessionRecordFile(pluginData, pid), record)
          await writeSessionHandoff(sessionHandoffFile(pluginData, pid), input.session_id)
        }
      }
    } catch (error) {
      process.stderr.write(`envoy: could not record the session id — ${messageFor(error)}\n`)
    }
  }

  const chosen = sessionConfigFile("codex", process.env)
  // A `!` command may run for its whole bound; with less left than that and the asks read, the
  // read takes only an outcome this process already has, and says when it has none.
  const runs = timeLeft(deadline) >= commandTimeoutMs(process.env) + OPEN_ASKS_TIMEOUT_MS
  const { dispatch, warnings } = await sessionDispatchSettings(chosen, process.env, {
    cwd: input.cwd,
    session: input.session_id,
    commands: runs ? "run" : "kept",
  })
  for (const warning of warnings) process.stdout.write(`envoy: ${warning}\n`)
  if (!dispatch.enabled) {
    if (dispatch.error !== null) {
      const why = runs ? "" : " (too little of this hook's time was left to run a command)"
      process.stdout.write(`Dispatch authored-ask summary unavailable${why}: ${dispatch.error}\n`)
    }
    return
  }
  process.stdout.write(`${CODEX_DISPATCH_NOTE}\n\n`)
  const asksMs = Math.min(OPEN_ASKS_TIMEOUT_MS, timeLeft(deadline))
  if (asksMs === 0) {
    process.stdout.write(
      "Dispatch authored-ask summary unavailable: this hook's time ran out before it could read the open asks\n",
    )
    return
  }
  try {
    // Under a token that carries a cut, Dispatch answers at that cut: the summary names a person
    // that the answer left out as left out at the cut, as `dispatch open-asks` does, not as
    // `asked of nobody`, and prints no `Left out at <cut>:` line (session-hook.ts's `openAsks`).
    const cut = new AnswerCut()
    const snapshot = await new DispatchClient(dispatch.url, dispatch.credential, fetch, {
      signal: AbortSignal.timeout(asksMs),
      userAgent: CODEX_HOOKS_USER_AGENT,
    }).openAsks(input.session_id, undefined, cut)
    process.stdout.write(
      `Dispatch authored-ask summary:\n${formatOpenAsksSummary(snapshot, dispatch.publicUrl ?? dispatch.url, { asOf: cut.cut })}\n`,
    )
  } catch (error) {
    process.stdout.write(`Dispatch authored-ask summary unavailable: ${messageFor(error)}\n`)
  }
}

if (import.meta.main) {
  const [mode] = process.argv.slice(2)
  try {
    if (mode === "session-start") await sessionStart(JSON.parse(await Bun.stdin.text()))
    else if (mode === "session-end") await sessionEnd(JSON.parse(await Bun.stdin.text()))
    else {
      throw new Error(
        `unknown mode ${JSON.stringify(mode)}; codex/hooks/hooks.json names session-start and session-end`,
      )
    }
  } catch (error) {
    process.stderr.write(`envoy: codex-hook: ${messageFor(error)}\n`)
  }
  process.exit(0)
}

// The Codex CLI's `SessionStart` and `SessionEnd` hooks for the Envoy plugin:
// `codex/hooks/hooks.json` runs `dist/codex-hook.js session-start` at a session's first prompt and
// again after `/new`, and `dist/codex-hook.js session-end` when Codex unloads a thread.
//
// At SessionStart it first holds the plugin version Codex runs the session's hooks from, so an
// install of a newer version leaves it in place until the codex process ends
// (`../src/codex/codex-version-hold`). Then it records the thread, where the plugin's MCP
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
import { messageFor } from "@legion/envoy-client/errors"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"
import { z } from "zod"
import { version as codexPackageVersion } from "../codex/package.json" with { type: "json" }
import { configuredValue, pluginDataDirectory } from "../src/claude-session"
import { acceptingCodexOwner, codexServersDirectory } from "../src/codex/codex-owner"
import {
  codexEndedFile,
  codexExecutable,
  codexHome,
  codexProcessId,
  codexSessionRecordFile,
  markSessionEnded,
  markSharedCodexThreadEnded,
  pruneCodexSessionRecords,
  readCodexSessionRecord,
  recordOfProcess,
  sharedAppServer,
  sharedCodexRecordFile,
  writeCodexSessionRecord,
  writeSharedCodexRecord,
} from "../src/codex/codex-session-record"
import { codexStandbyLogFile, spawnCodexEnvoyStandby } from "../src/codex/codex-standby"
import { holdCodexPluginVersion } from "../src/codex/codex-version-hold"
import { processStarted, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  leavesReadToReader,
  openAsksFromReader,
  readerEntryBeside,
  readOpenAsks,
} from "./detached-reader"

/** How long the open-asks read may take before the summary says it is unavailable. */
const OPEN_ASKS_TIMEOUT_MS = 3_000

/** Limit gate acquisition so the hook can report failure inside the timeout
 *  `codex/hooks/hooks.json` gives it (tests/hooks-timeout.test.ts). */
const SHARED_RECORD_TIMEOUT_MS = 3_000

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
  const shared = sharedAppServer(pid)
  const file = shared
    ? sharedCodexRecordFile(pluginData, pid, input.session_id)
    : codexSessionRecordFile(pluginData, pid)
  const record = await readCodexSessionRecord(file)
  if (record === undefined || record.session_id !== input.session_id) return
  if (!recordOfProcess(record, pid)) return
  if (shared) {
    if (record.generation !== undefined) await markSharedCodexThreadEnded(file, record.generation)
  } else await markSessionEnded(pluginData, pid, input.session_id)
}

async function sessionStart(raw: unknown): Promise<void> {
  const input = SessionStartInput.parse(raw)
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (pluginData === undefined) {
    process.stderr.write("envoy: PLUGIN_DATA is unset, so this session's id was not recorded\n")
  } else {
    const pid = codexProcessId()
    const started = processStarted(pid)
    try {
      await pruneCodexSessionRecords(pluginData)
    } catch (error) {
      process.stderr.write(`envoy: could not prune old session records — ${messageFor(error)}\n`)
    }
    // Codex runs this session's hooks from PLUGIN_ROOT until it ends, and an install of a newer
    // version removes that directory unless a codex process holds it (`codex-version-hold`). The
    // hook only holds; the MCP server and the standby sweep, so no sweep delays the session record.
    const root = configuredValue(process.env["PLUGIN_ROOT"])
    if (root !== undefined && started !== undefined) {
      try {
        await holdCodexPluginVersion(
          root,
          pluginData,
          { pid, started },
          (text) => {
            process.stderr.write(`envoy: ${text}\n`)
          },
          AbortSignal.timeout(3_000),
          { sweepAfter: false },
        )
      } catch (error) {
        process.stderr.write(
          `envoy: could not hold the plugin version this session runs, which an install of a newer one may remove — ${messageFor(error)}\n`,
        )
      }
    }
    try {
      if (input.transcript_path === null || input.transcript_path === undefined) {
        // A fork (`/side`, `/btw`) or an ephemeral session (`codex exec --ephemeral`): it keeps no
        // transcript, recording a fork would move its session's registration to it, and Codex
        // refuses `codex queue` for an ephemeral thread, so nothing could reach it.
        process.stdout.write(`${NO_TRANSCRIPT_NOTE}\n\n`)
      } else if (started === undefined) {
        process.stderr.write(
          `envoy: this session was not recorded, because the start of codex process ${pid} cannot be read; it gets no Envoy messages\n`,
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
        if (sharedAppServer(pid)) {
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
          const servers = codexServersDirectory(pluginData, pid)
          if (recorded && (await acceptingCodexOwner(servers)) === undefined) {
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
  const { dispatch, warnings } = await sessionDispatchSettings(chosen, process.env, {
    cwd: input.cwd,
    session: input.session_id,
  })
  for (const warning of warnings) process.stdout.write(`envoy: ${warning}\n`)
  if (!dispatch.enabled) {
    if (dispatch.error !== null) {
      process.stdout.write(`Dispatch authored-ask summary unavailable: ${dispatch.error}\n`)
    }
    return
  }
  process.stdout.write(`${CODEX_DISPATCH_NOTE}\n\n`)
  // A read whose credential is a trade of this machine's device login is the session's detached
  // reader's (`./detached-reader`), which this hook waits on within the same bound.
  const read = leavesReadToReader(dispatch)
    ? await openAsksFromReader({
        entry: readerEntryBeside(import.meta.url),
        session: input.session_id,
        cwd: input.cwd,
        host: "codex",
        dispatchUrl: dispatch.url,
        waitMs: OPEN_ASKS_TIMEOUT_MS,
      })
    : await readOpenAsks(dispatch, input.session_id, {
        deadlineMs: OPEN_ASKS_TIMEOUT_MS,
        userAgent: CODEX_HOOKS_USER_AGENT,
      })
  process.stdout.write(
    "snapshot" in read
      ? `Dispatch authored-ask summary:\n${formatOpenAsksSummary(read.snapshot, dispatch.publicUrl ?? dispatch.url, { asOf: read.asOf })}\n`
      : `Dispatch authored-ask summary unavailable: ${read.reason}\n`,
  )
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

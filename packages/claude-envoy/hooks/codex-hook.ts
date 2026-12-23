import { rm } from "node:fs/promises"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { formatOpenAsksSummary } from "@legion/envoy-client/dispatch-execute"
import { messageFor } from "@legion/envoy-client/errors"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"
import { z } from "zod"
import { version as codexPackageVersion } from "../codex/package.json" with { type: "json" }
import { pluginDataDirectory } from "../src/claude-session"
import { codexInboxDirectory, startContext } from "../src/codex/codex-inbox"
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
import { processStarted, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  leavesReadToReader,
  openAsksFromReader,
  readerEntryBeside,
  readOpenAsks,
} from "./detached-reader"

const OPEN_ASKS_TIMEOUT_MS = 3_000

const SHARED_RECORD_TIMEOUT_MS = 3_000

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
  const written: string[] = []
  try {
    await startSession(input, (text) => {
      written.push(text)
    })
  } finally {
    // Codex trims a hook's plain output, so the record is of the trimmed text.
    const text = written.join("").trim()
    const pluginData = pluginDataDirectory(process.env, "codex")
    let context = text
    if (text !== "" && pluginData !== undefined) {
      try {
        context = await startContext(
          codexInboxDirectory(pluginData, input.session_id),
          text,
          input.transcript_path ?? undefined,
        )
      } catch (error) {
        process.stderr.write(
          `envoy: this session's start context was not recorded — ${messageFor(error)}\n`,
        )
      }
    }
    if (context !== "") process.stdout.write(`${context}\n`)
  }
}

async function startSession(
  input: z.infer<typeof SessionStartInput>,
  write: (text: string) => void,
): Promise<void> {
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
      const started = processStarted(pid)
      if (input.transcript_path === null || input.transcript_path === undefined) {
        write(`${NO_TRANSCRIPT_NOTE}\n\n`)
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
          const servers = codexServersDirectory(pluginData, pid)
          if (recorded && (await acceptingCodexOwner(servers)) === undefined) {
            const bundle = join(dirname(fileURLToPath(import.meta.url)), "envoy-channel.js")
            const child = spawnCodexEnvoyStandby(
              bundle,
              pid,
              started,
              codexStandbyLogFile(servers),
              { kind: "hook", stateDirectory: pluginData },
            )
            child.once("error", (error) => {
              process.stderr.write(
                `envoy: could not start the Codex Envoy standby — ${messageFor(error)}\n`,
              )
            })
          }
        } else {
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
  for (const warning of warnings) write(`envoy: ${warning}\n`)
  if (!dispatch.enabled) {
    if (dispatch.error !== null) {
      write(`Dispatch authored-ask summary unavailable: ${dispatch.error}\n`)
    }
    return
  }
  write(`${CODEX_DISPATCH_NOTE}\n\n`)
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
  write(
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

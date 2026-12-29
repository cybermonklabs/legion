import { rm } from "node:fs/promises"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { formatOpenAsksSummary } from "@legion/envoy-client/dispatch-execute"
import { registeredCodexSession } from "@legion/envoy-client/dispatch-session-directory"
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
import { threadIdShape } from "../src/codex/codex-thread-id"
import { codexSources, isForkOf } from "../src/codex/codex-transcript-sources"
import {
  readSessionHandoff,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  keepTranscriptSources,
  reportUnkeptSources,
  SOURCES_READ_MS,
} from "../src/transcript-sources"
import {
  AFTER_READS_MS,
  HOOK_WRITES_MS,
  hookDeadline,
  OPEN_ASKS_TIMEOUT_MS,
  SESSION_END_HOOK_TIMEOUT_MS,
  SESSION_START_HOOK_TIMEOUT_MS,
  SHARED_RECORD_TIMEOUT_MS,
  timeLeft,
} from "./codex-hook-bounds"
import {
  leavesReadToReader,
  openAsksFromReader,
  readerEntryBeside,
  readOpenAsks,
} from "./detached-reader"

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
    if (record === undefined) continue
    if (!shared || record.session_id === input.session_id) records.push({ file, shared, record })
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

async function comesFromServed(handoff: string, home: string, rollout: string): Promise<boolean> {
  try {
    const served = await readSessionHandoff(handoff)
    return served !== undefined && (await isForkOf(home, rollout, served))
  } catch (error) {
    process.stderr.write(
      `envoy: could not read which session this fork came from, so it follows none of the earlier topics — ${messageFor(error)}\n`,
    )
    return false
  }
}

async function keepSources(
  transcript: string,
  { session_id, source }: z.infer<typeof SessionStartInput>,
  home: string,
  readMs: number,
): Promise<void> {
  await reportUnkeptSources(() =>
    keepTranscriptSources({
      session: registeredCodexSession(process.env) ?? session_id,
      sources: (kept) =>
        codexSources({
          home,
          kept,
          readUntil: performance.now() + Math.min(readMs, SOURCES_READ_MS),
          rollout: transcript,
          source,
          thread: session_id,
        }),
      transcript,
    }),
  )
}

async function sessionStart(raw: unknown): Promise<void> {
  const input = SessionStartInput.parse(raw)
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
        process.stdout.write(`${NO_TRANSCRIPT_NOTE}\n\n`)
      } else if (started === undefined) {
        process.stderr.write(
          `envoy: this session was not recorded, because the start of codex process ${pid} cannot be read (${failure}); it gets no Envoy messages\n`,
        )
      } else {
        const home = codexHome(process.env)
        await keepSources(input.transcript_path, input, home, readMs())
        const record = {
          codex_executable: codexExecutable(pid) ?? null,
          codex_home: home,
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
        if (shared === undefined) {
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
          const handoff = sessionHandoffFile(pluginData, pid)
          await writeSessionHandoff(
            handoff,
            input.session_id,
            input.source === "fork" &&
              (await comesFromServed(handoff, record.codex_home, record.transcript_path)),
          )
        }
      }
    } catch (error) {
      process.stderr.write(`envoy: could not record the session id — ${messageFor(error)}\n`)
    }
  }

  const chosen = sessionConfigFile("codex", process.env)
  const session = registeredCodexSession(process.env) ?? input.session_id
  let commandKept = false
  const { dispatch, warnings } = await sessionDispatchSettings(chosen, process.env, {
    cwd: input.cwd,
    session,
    commands: () => {
      if (timeLeft(deadline) >= commandTimeoutMs(process.env) + OPEN_ASKS_TIMEOUT_MS) return "run"
      commandKept = true
      return "kept"
    },
  })
  for (const warning of warnings) process.stdout.write(`envoy: ${warning}\n`)
  if (!dispatch.enabled) {
    if (dispatch.error !== null) {
      const why = commandKept ? " (too little of this hook's time was left to run a command)" : ""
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
  const read = leavesReadToReader(dispatch)
    ? await openAsksFromReader({
        entry: readerEntryBeside(import.meta.url),
        session,
        cwd: input.cwd,
        host: "codex",
        dispatchUrl: dispatch.url,
        waitMs: asksMs,
      })
    : await readOpenAsks(dispatch, session, {
        deadlineMs: asksMs,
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

import { mkdir, rm } from "node:fs/promises"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import {
  CODEX_REFUSAL,
  type CodexLaunch,
  codexRelayCall,
  codexThreadAdmitted,
  nearestCodexLaunch,
} from "@legion/envoy-client/codex-dispatch"
import { formatOpenAsksSummary } from "@legion/envoy-client/dispatch-execute"
import { commandTimeoutMs } from "@legion/envoy-client/envoy-config"
import { messageFor } from "@legion/envoy-client/errors"
import {
  codexWorkerAdmitted,
  codexWorkerLaunch,
  sessionConfigFile,
  sessionDispatchSettings,
} from "@legion/envoy-client/session-settings"
import { z } from "zod"
import { version as codexPackageVersion } from "../codex/package.json" with { type: "json" }
import { pluginDataDirectory } from "../src/claude-session"
import { codexInboxDirectory, startContext } from "../src/codex/codex-inbox"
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
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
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
  const sharedFile = threadIdShape(input.session_id)
    ? sharedCodexRecordFile(pluginData, pid, input.session_id)
    : undefined
  const launch = nearestCodexLaunch(process.env)?.launch
  if (sharedFile && launch?.pid === pid && codexThreadAdmitted(launch, input.session_id)) {
    await mkdir(dirname(sharedFile), { mode: 0o700, recursive: true })
    await markSharedCodexThreadEnded(sharedFile, launch.marker)
  }
  const files = [
    { file: codexSessionRecordFile(pluginData, pid), shared: false },
    ...(sharedFile === undefined ? [] : [{ file: sharedFile, shared: true }]),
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
  const launch = nearestCodexLaunch(process.env)?.launch
  if (launch === undefined ? !codexWorkerLaunch(process.env) : !codexThreadAdmitted(launch, input.session_id)) {
    process.stdout.write(`${CODEX_REFUSAL}\n`)
    return
  }
  const written: string[] = []
  try {
    await startSession(input, launch, (text) => {
      written.push(text)
    })
  } finally {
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
  launch: CodexLaunch | undefined,
  write: (text: string) => void,
): Promise<void> {
  const launchMarker = launch?.marker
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
        write(`${NO_TRANSCRIPT_NOTE}\n\n`)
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
              launchMarker,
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
            // The hook is the only process that can prove this ancestry before
            // it exits. An elected child alone cannot prove who started it.
            if (launch?.standbyRegistration && child.pid !== undefined) {
              await codexRelayCall(launch, "inbox", {
                thread: input.session_id,
                directory: codexInboxDirectory(pluginData, input.session_id),
                standbyPid: child.pid,
              }, AbortSignal.timeout(Math.max(1, timeLeft(deadline))))
            }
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

  if (launchMarker === undefined && !(await codexWorkerAdmitted(process.env, input.session_id))) return
  const chosen = sessionConfigFile("codex", process.env)
  let commandKept = false
  const { dispatch, warnings } = await sessionDispatchSettings(chosen, process.env, {
    cwd: input.cwd,
    session: input.session_id,
    commands: () => {
      if (timeLeft(deadline) >= commandTimeoutMs(process.env) + OPEN_ASKS_TIMEOUT_MS) return "run"
      commandKept = true
      return "kept"
    },
  })
  for (const warning of warnings) write(`envoy: ${warning}\n`)
  if (!dispatch.enabled) {
    if (dispatch.error !== null) {
      const why = commandKept ? " (too little of this hook's time was left to run a command)" : ""
      write(`Dispatch authored-ask summary unavailable${why}: ${dispatch.error}\n`)
    }
    return
  }
  write(`${CODEX_DISPATCH_NOTE}\n\n`)
  const asksMs = Math.min(OPEN_ASKS_TIMEOUT_MS, timeLeft(deadline))
  if (asksMs === 0) {
    write(
      "Dispatch authored-ask summary unavailable: this hook's time ran out before it could read the open asks\n",
    )
    return
  }
  const read = leavesReadToReader(dispatch)
    ? await openAsksFromReader({
        entry: readerEntryBeside(import.meta.url),
        session: input.session_id,
        cwd: input.cwd,
        host: "codex",
        dispatchUrl: dispatch.url,
        waitMs: asksMs,
      })
    : await readOpenAsks(dispatch, input.session_id, {
        deadlineMs: asksMs,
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

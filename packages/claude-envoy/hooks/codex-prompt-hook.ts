import { messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { pluginDataDirectory } from "../src/claude-session"
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  noteHookTake,
  retryHookTake,
  takeInbox,
} from "../src/codex/codex-inbox"
import {
  forgetShownLines,
  hookProcesses,
  isRootsHook,
  writeHookContext,
} from "../src/codex/codex-hook-output"
import { processIdentity } from "../src/codex/codex-process-reads"
import { isPersonsTurn } from "../src/codex/codex-rollouts"
import { readServedCodexSession, serveCodexSession } from "../src/codex/codex-served-session"
import { codexProcessId, recordOfProcess } from "../src/codex/codex-session-record"

const PromptInput = z.object({
  session_id: z.string().min(1),
  turn_id: z.string().min(1),
  transcript_path: z.string().nullable(),
  cwd: z.string().min(1),
  agent_id: z.string().optional(),
})

function ownPrompt(raw: unknown) {
  const { agent_id, cwd, session_id, transcript_path, turn_id } = PromptInput.parse(raw)
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (pluginData === undefined || transcript_path === null) return undefined
  if (!isRootsHook(session_id, transcript_path, agent_id)) return undefined
  return { cwd, pluginData, session_id, transcript_path, turn_id }
}

type OwnPrompt = NonNullable<ReturnType<typeof ownPrompt>>

async function returnToThread(prompt: OwnPrompt): Promise<void> {
  const { cwd, pluginData, session_id, transcript_path, turn_id } = prompt
  const pid = codexProcessId()
  const served = await readServedCodexSession(pluginData, pid)
  if (served === undefined) return
  const { isMoveOver, record } = served
  const hasBegun = record.session_id === session_id
  if (hasBegun && isMoveOver) return
  if (!recordOfProcess(record, processIdentity(pid).started)) return
  if (!hasBegun && !(await isPersonsTurn(transcript_path, turn_id))) return
  const moved = { ...record, cwd, session_id, source: "resume", transcript_path }
  await serveCodexSession(pluginData, pid, hasBegun ? record : moved)
}

async function showStatusLines({ pluginData, session_id, turn_id }: OwnPrompt): Promise<void> {
  const inbox = codexInboxDirectory(pluginData, session_id)
  const id = crypto.randomUUID()
  let processes: ReturnType<typeof hookProcesses> | undefined
  const taken = await takeInbox(inbox, "prompt hook", HOOK_CONTEXT_MAX_BYTES, async (name) => {
    processes ??= hookProcesses(pluginData, session_id)
    const note = { id, ...(await processes), turnId: turn_id, toolUseId: null }
    return await noteHookTake(inbox, name, note)
  })
  if (taken.length === 0) return
  try {
    await writeHookContext("UserPromptSubmit", inboxContext(taken.map(({ item }) => item)))
  } catch (error) {
    const returns = await Promise.allSettled(
      taken.map(async ({ name }) => retryHookTake(inbox, name)),
    )
    for (const each of returns) {
      if (each.status === "rejected") say("put a status line back")(each.reason)
    }
    throw error
  }
  if (!(process.env["LEGION_CONTROL"] === "killed-forget")) forgetShownLines(inbox, taken)
}

const say =
  (what: string) =>
  (error: unknown): void => {
    process.stderr.write(`envoy: could not ${what} — ${messageFor(error)}\n`)
  }

try {
  const prompt = ownPrompt(JSON.parse(await Bun.stdin.text()))
  if (prompt !== undefined) {
    await returnToThread(prompt).catch(say("record that this Codex went back to the session"))
    await showStatusLines(prompt).catch(say("show the session its waiting status lines"))
  }
} catch (error) {
  say("read what Codex says about this prompt")(error)
}
process.exit(0)

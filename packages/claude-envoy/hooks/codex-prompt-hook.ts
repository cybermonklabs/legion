import { messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { pluginDataDirectory } from "../src/claude-session"
import { processIdentity } from "../src/codex/codex-process-reads"
import { rolloutThreadId } from "../src/codex/codex-rollout-name"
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

async function returnToThread(raw: unknown): Promise<void> {
  const { agent_id, cwd, session_id, transcript_path, turn_id } = PromptInput.parse(raw)
  const pluginData = pluginDataDirectory(process.env, "codex")
  if (pluginData === undefined || agent_id !== undefined || transcript_path === null) return
  if (rolloutThreadId(transcript_path) !== session_id.toLowerCase()) return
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

try {
  await returnToThread(JSON.parse(await Bun.stdin.text()))
} catch (error) {
  process.stderr.write(
    `envoy: could not record that this Codex went back to the session — ${messageFor(error)}\n`,
  )
}
process.exit(0)

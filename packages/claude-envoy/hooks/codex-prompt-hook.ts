import { rm } from "node:fs/promises"
import { messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { pluginDataDirectory } from "../src/claude-session"
import { processIdentity } from "../src/codex/codex-process-reads"
import { rolloutThreadId } from "../src/codex/codex-rollout-name"
import { isPersonsTurn } from "../src/codex/codex-rollouts"
import {
  codexEndedFile,
  codexProcessId,
  codexSessionRecordFile,
  readCodexSessionRecord,
  recordOfProcess,
  writeCodexSessionRecord,
} from "../src/codex/codex-session-record"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"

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
  const file = codexSessionRecordFile(pluginData, pid)
  const record = await readCodexSessionRecord(file)
  if (record === undefined || record.session_id === session_id) return
  if (!recordOfProcess(record, processIdentity(pid).started)) return
  if (!(await isPersonsTurn(transcript_path, turn_id))) return
  await rm(codexEndedFile(pluginData, pid, session_id), { force: true })
  await writeCodexSessionRecord(file, {
    ...record,
    cwd,
    session_id,
    source: "resume",
    transcript_path,
  })
  await writeSessionHandoff(sessionHandoffFile(pluginData, pid), session_id)
}

try {
  await returnToThread(JSON.parse(await Bun.stdin.text()))
} catch (error) {
  process.stderr.write(
    `envoy: could not record that this Codex went back to the session — ${messageFor(error)}\n`,
  )
}
process.exit(0)

import { rm } from "node:fs/promises"
import { messageFor } from "@legion/envoy-client/errors"
import {
  leftSessionFile,
  readSessionHandoff,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../session-identity"
import { writeAtomicStateFile } from "../session-state"
import { codexInboxDirectory, discardStatusLines } from "./codex-inbox"
import {
  type CodexSessionRecord,
  codexEndedFile,
  codexSessionRecordFile,
  readCodexSessionRecord,
  writeCodexSessionRecord,
} from "./codex-session-record"
import { isForkOf } from "./codex-transcript-sources"

export interface ServedCodexSession {
  readonly record: CodexSessionRecord
  readonly isMoveOver: boolean
}

export async function readServedCodexSession(
  stateDirectory: string,
  pid: number,
): Promise<ServedCodexSession | undefined> {
  const file = codexSessionRecordFile(stateDirectory, pid)
  let record = await readCodexSessionRecord(file)
  while (record !== undefined) {
    const registered = await readSessionHandoff(sessionHandoffFile(stateDirectory, pid))
    const now = await readCodexSessionRecord(file)
    if (now?.session_id === record.session_id) {
      return { record: now, isMoveOver: registered === now.session_id }
    }
    record = now
  }
  return undefined
}

async function comesFromRegistered(
  handoff: string,
  { codex_home, transcript_path }: CodexSessionRecord,
): Promise<boolean> {
  try {
    const registered = await readSessionHandoff(handoff)
    return registered !== undefined && (await isForkOf(codex_home, transcript_path, registered))
  } catch (error) {
    process.stderr.write(
      `envoy: could not read which session this fork came from, so it follows none of the earlier topics — ${messageFor(error)}\n`,
    )
    return false
  }
}

export async function serveCodexSession(
  stateDirectory: string,
  pid: number,
  record: CodexSessionRecord,
): Promise<void> {
  const handoff = sessionHandoffFile(stateDirectory, pid)
  const isFork = record.source === "fork" && (await comesFromRegistered(handoff, record))
  const file = codexSessionRecordFile(stateDirectory, pid)
  const served = await readCodexSessionRecord(file, () => undefined)
  if (served?.session_id !== record.session_id) {
    await discardStatusLines(codexInboxDirectory(stateDirectory, record.session_id))
    if (served !== undefined && served.codex_started === record.codex_started) {
      await writeAtomicStateFile(
        leftSessionFile(handoff, record.session_id),
        `${served.session_id}\n`,
      )
    }
  }
  await rm(codexEndedFile(stateDirectory, pid, record.session_id), { force: true })
  await writeCodexSessionRecord(file, record)
  await writeSessionHandoff(handoff, record.session_id, isFork)
}

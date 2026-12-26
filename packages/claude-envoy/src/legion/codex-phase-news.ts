import { Database } from "bun:sqlite"
import { constants } from "node:fs"
import { lstat, mkdir, open } from "node:fs/promises"
import { dirname, isAbsolute, join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { threadIdShape } from "../codex/codex-thread-id"

export function codexPhaseNewsDirectory(home: string, threadId: string): string {
  if (!isAbsolute(home) || !threadIdShape(threadId)) {
    throw new Error("Codex phase news requires the native parent thread and home")
  }
  return join(home, ".legion-phase-news", threadId)
}

interface PhaseSource {
  readonly home: string
  readonly sessionID: string
  readonly claimToken: string
  readonly generation: number
}

async function privateDirectory(path: string): Promise<void> {
  await mkdir(path, { mode: 0o700 }).catch((error: unknown) => {
    if (!hasErrnoCode(error, "EEXIST")) throw error
  })
  const info = await lstat(path)
  if (!info.isDirectory() || (info.mode & 0o777) !== 0o700 || info.uid !== process.getuid?.()) {
    throw new Error("The Codex phase news directory must be private and owned by the worker")
  }
}

async function openPhaseNews(source: PhaseSource): Promise<Database> {
  const directory = codexPhaseNewsDirectory(source.home, source.sessionID)
  await privateDirectory(dirname(directory))
  await privateDirectory(directory)
  const path = join(directory, "phase-inputs.sqlite")
  const file = await open(path, constants.O_CREAT | constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK, 0o600)
  try {
    const info = await file.stat()
    if (!info.isFile() || (info.mode & 0o777) !== 0o600 || info.uid !== process.getuid?.()) {
      throw new Error("The Codex phase inputs must be a private file owned by the worker")
    }
  } finally {
    await file.close()
  }
  const database = new Database(path, { strict: true })
  try {
    database.exec(`
      PRAGMA busy_timeout = 500;
      CREATE TABLE IF NOT EXISTS phase_input (
        sequence INTEGER PRIMARY KEY,
        claim_token TEXT NOT NULL,
        generation INTEGER NOT NULL,
        wait_id TEXT,
        wake_at TEXT,
        inbox TEXT,
        entry TEXT,
        settled INTEGER NOT NULL DEFAULT 0,
        UNIQUE (claim_token, inbox, entry)
      );
    `)
    return database
  } catch (error) {
    database.close()
    throw error
  }
}

export async function recordCodexWait(source: PhaseSource, waitId: string, wakeAt: string): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.run(
      "INSERT INTO phase_input (claim_token, generation, wait_id, wake_at) VALUES (?, ?, ?, ?)",
      [source.claimToken, source.generation, waitId, wakeAt],
    )
  } finally {
    database.close()
  }
}

export async function prepareCodexHookNews(source: PhaseSource, inbox: string, entry: string): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.run(
      `INSERT INTO phase_input (claim_token, generation, inbox, entry) VALUES (?, ?, ?, ?)
       ON CONFLICT (claim_token, inbox, entry) DO NOTHING`,
      [source.claimToken, source.generation, inbox, entry],
    )
  } finally {
    database.close()
  }
}

interface HookNews {
  readonly sequence: number
  readonly inbox: string
  readonly entry: string
  readonly waitId: string | null
}

export async function readCodexPhaseNews(source: PhaseSource, includeHookTakes: boolean) {
  const database = await openPhaseNews(source)
  try {
    const wait = database.query<{ id: string; wakeAt: string }, [string, number]>(`
      SELECT wait_id AS id, wake_at AS wakeAt FROM phase_input
      WHERE claim_token = ? AND generation <= ? AND wait_id IS NOT NULL
      ORDER BY generation DESC, sequence DESC LIMIT 1
    `).get(source.claimToken, source.generation)
    if (!includeHookTakes) return { wait, hooks: [] }
    const hooks = database.query<HookNews, [string, number]>(`
      SELECT hook.sequence, hook.inbox, hook.entry, (
        SELECT declared.wait_id FROM phase_input AS declared
        WHERE declared.claim_token = hook.claim_token AND declared.generation <= hook.generation
          AND declared.sequence < hook.sequence AND declared.wait_id IS NOT NULL
        ORDER BY declared.generation DESC, declared.sequence DESC LIMIT 1
      ) AS waitId
      FROM phase_input AS hook
      WHERE hook.claim_token = ? AND hook.generation <= ? AND hook.entry IS NOT NULL AND hook.settled = 0
      ORDER BY hook.sequence
    `).all(source.claimToken, source.generation)
    return { wait, hooks }
  } finally {
    database.close()
  }
}

export async function completeCodexHookNews(source: PhaseSource, receipt: HookNews): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.run(
      "UPDATE phase_input SET settled = 1 WHERE claim_token = ? AND sequence = ? AND entry = ?",
      [source.claimToken, receipt.sequence, receipt.entry],
    )
  } finally {
    database.close()
  }
}

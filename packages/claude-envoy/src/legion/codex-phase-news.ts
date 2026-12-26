import { Database } from "bun:sqlite"
import { createHash } from "node:crypto"
import { closeSync, constants, fsyncSync, openSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { lstat, mkdir, open } from "node:fs/promises"
import { dirname, isAbsolute, join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import type { RetainedUserTurnRequest } from "@legion/pi-shared/accept-user-turn"
import { z } from "zod"
import { threadIdShape } from "../codex/codex-thread-id"
import { writeAtomicStateFile } from "../session-state"
import { recordTakenMessage } from "../taken-messages"

export function codexPhaseNewsDirectory(home: string, threadId: string): string {
  if (!isAbsolute(home) || !threadIdShape(threadId)) {
    throw new Error("Codex phase news requires the native parent thread and home")
  }
  return join(home, ".legion-phase-news", threadId)
}

export interface PhaseSource {
  readonly home: string
  readonly sessionID: string
  readonly claimToken: string
  readonly generation: number
}

export function writeCodexObservedWait(source: PhaseSource, waitId: string | undefined): void {
  const path = join(codexPhaseNewsDirectory(source.home, source.sessionID), `observed-wait-${source.generation}`)
  const temporary = `${path}.${crypto.randomUUID()}.tmp`
  try {
    const file = openSync(temporary, "wx", 0o600)
    try {
      writeFileSync(file, waitId ?? "")
      fsyncSync(file)
    } finally {
      closeSync(file)
    }
    renameSync(temporary, path)
  } catch (error) {
    rmSync(temporary, { force: true })
    throw error
  }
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

async function openPhaseNews(source: Pick<PhaseSource, "home" | "sessionID">): Promise<Database> {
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
        waiting_on TEXT,
        wake_at TEXT,
        inbox TEXT,
        entry TEXT,
        output_digest TEXT,
        update_mark TEXT,
        take_generation INTEGER,
        message_id TEXT,
        turn_id TEXT,
        reservation TEXT,
        host_confirmed INTEGER NOT NULL DEFAULT 0,
        settled INTEGER NOT NULL DEFAULT 0,
        UNIQUE (claim_token, inbox, entry)
      );
      CREATE TABLE IF NOT EXISTS managed_handoff (
        claim_token TEXT NOT NULL,
        message_id TEXT NOT NULL,
        sequence INTEGER NOT NULL UNIQUE,
        client_id TEXT NOT NULL UNIQUE,
        content TEXT NOT NULL,
        event_id TEXT,
        declaration INTEGER,
        wait_id TEXT,
        hook_declaration INTEGER,
        admission TEXT NOT NULL DEFAULT 'prepared'
          CHECK (admission IN ('prepared', 'attempted', 'accepted')),
        PRIMARY KEY (claim_token, message_id)
      );
      CREATE TABLE IF NOT EXISTS managed_acceptance (
        claim_token TEXT NOT NULL,
        generation INTEGER NOT NULL,
        message_id TEXT NOT NULL,
        attempt INTEGER NOT NULL,
        request TEXT NOT NULL,
        declaration INTEGER,
        wait_id TEXT,
        PRIMARY KEY (claim_token, message_id, attempt)
      );
    `)
    return database
  } catch (error) {
    database.close()
    throw error
  }
}

export interface CodexWaitDeclaration {
  readonly sequence: number
  readonly id: string | null
  readonly refused: number
  readonly waitingOn: string
  readonly wakeAt: string
}

export async function prepareCodexWait(
  source: PhaseSource,
  wait: { readonly waitingOn: string; readonly wakeAt: string },
): Promise<number> {
  const database = await openPhaseNews(source)
  try {
    const receipt = database.query<{ sequence: number }, [string, number, string, string]>(`
      INSERT INTO phase_input (claim_token, generation, waiting_on, wake_at)
      VALUES (?, ?, ?, ?) RETURNING sequence
    `).get(source.claimToken, source.generation, wait.waitingOn.trim(), wait.wakeAt)
    if (receipt === null) throw new Error("The Codex wait declaration receipt was not written")
    const directory = codexPhaseNewsDirectory(source.home, source.sessionID)
    const fenceFile = join(directory, "wait-declaration-sequence")
    database.exec("BEGIN IMMEDIATE")
    try {
      const latest = database.query<{ sequence: number }, []>(`
        SELECT MAX(sequence) AS sequence FROM phase_input WHERE waiting_on IS NOT NULL
      `).get()
      if (latest === null || latest.sequence < receipt.sequence) {
        throw new Error("The Codex wait declaration fence is missing")
      }
      await writeAtomicStateFile(fenceFile, String(latest.sequence))
      for (const path of [fenceFile, directory]) {
        const file = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW)
        try {
          await file.sync()
        } finally {
          await file.close()
        }
      }
    } finally {
      database.exec("ROLLBACK")
    }
    return receipt.sequence
  } finally {
    database.close()
  }
}

export async function readCodexWait(
  source: PhaseSource, sequence: number,
): Promise<CodexWaitDeclaration | null> {
  const database = await openPhaseNews(source)
  try {
    return database.query<CodexWaitDeclaration, [string, number, number]>(`
      SELECT sequence, wait_id AS id, settled AS refused, waiting_on AS waitingOn, wake_at AS wakeAt FROM phase_input
      WHERE claim_token = ? AND generation <= ? AND sequence = ? AND waiting_on IS NOT NULL
    `).get(source.claimToken, source.generation, sequence)
  } finally {
    database.close()
  }
}

export async function readPriorCodexWait(
  source: PhaseSource, sequence: number,
): Promise<CodexWaitDeclaration | null> {
  const database = await openPhaseNews(source)
  try {
    return database.query<CodexWaitDeclaration, [string, number, number]>(`
      SELECT sequence, wait_id AS id, settled AS refused, waiting_on AS waitingOn, wake_at AS wakeAt FROM phase_input
      WHERE claim_token = ? AND generation <= ? AND sequence < ? AND waiting_on IS NOT NULL AND settled = 0
      ORDER BY generation DESC, sequence DESC LIMIT 1
    `).get(source.claimToken, source.generation, sequence)
  } finally {
    database.close()
  }
}

export async function refuseCodexWait(source: PhaseSource, sequence: number): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.run(
      `UPDATE phase_input SET settled = 1
       WHERE claim_token = ? AND generation = ? AND sequence = ? AND waiting_on IS NOT NULL AND wait_id IS NULL`,
      [source.claimToken, source.generation, sequence],
    )
  } finally {
    database.close()
  }
}

export async function confirmCodexWait(
  source: PhaseSource,
  sequence: number,
  waitId: string,
  wakeAt: string,
  onlyUnconfirmed = false,
): Promise<boolean> {
  const database = await openPhaseNews(source)
  try {
    const result = database.run(
      `UPDATE phase_input SET wait_id = ?, wake_at = ?
       WHERE claim_token = ? AND generation <= ? AND sequence = ? AND waiting_on IS NOT NULL AND settled = 0
         AND (? = 0 OR wait_id IS NULL)`,
      [waitId, wakeAt, source.claimToken, source.generation, sequence, Number(onlyUnconfirmed)],
    )
    if (!onlyUnconfirmed && result.changes !== 1) {
      throw new Error("The Codex wait declaration receipt is missing")
    }
    return result.changes === 1
  } finally {
    database.close()
  }
}

export async function hasCompetingCodexWait(
  source: PhaseSource, declaration: CodexWaitDeclaration, reportedId: string,
): Promise<boolean> {
  const database = await openPhaseNews(source)
  try {
    const candidates = database.query<{ id: string | null; wakeAt: string }, [string, number, number, string, string]>(`
      SELECT wait_id AS id, wake_at AS wakeAt FROM phase_input
      WHERE claim_token = ? AND generation <= ? AND sequence <> ? AND waiting_on = ?
        AND (wait_id IS NULL OR wait_id = ?) AND settled = 0
    `).all(source.claimToken, source.generation, declaration.sequence, declaration.waitingOn, reportedId)
    return candidates.some(({ id, wakeAt }) => id === reportedId || Date.parse(wakeAt) === Date.parse(declaration.wakeAt))
  } finally {
    database.close()
  }
}

export function codexHookContextDigest(context: string): string {
  return createHash("sha256").update(context.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "")).digest("hex")
}

export interface ManagedCodexHandoff {
  readonly inbox: string
  readonly entry: string
  readonly clientId: string
  readonly messageId: string
  readonly content: string
  readonly eventId: string | null
  readonly declaration: number | null
  readonly waitId: string | null
  readonly generation: number
  readonly admission: "prepared" | "attempted" | "accepted"
  readonly hostConfirmed: number
}

const managedHandoffs = `
  SELECT hook.inbox, hook.entry, hook.generation, hook.host_confirmed AS hostConfirmed,
    native.client_id AS clientId, native.message_id AS messageId, native.content,
    native.event_id AS eventId, native.declaration, native.wait_id AS waitId, native.admission
  FROM managed_handoff AS native JOIN phase_input AS hook ON hook.sequence = native.sequence
  WHERE native.claim_token = ? AND hook.generation <= ?
`

const RetainedAcceptRequest = z.strictObject({
  key: z.uuid(),
  proof: z.string().optional(),
  timing: z.strictObject({
    envoy_stored_at: z.string(),
    plugin_receipt_to_accept_ms: z.number().nonnegative(),
  }).optional(),
})

const activeWait = `
  SELECT sequence, wait_id AS id FROM phase_input
  WHERE claim_token = ? AND generation <= ? AND waiting_on IS NOT NULL AND settled = 0
  ORDER BY generation DESC, sequence DESC LIMIT 1
`

export async function retainManagedCodexAcceptance(
  source: PhaseSource,
  messageId: string,
  attempt: number,
  create?: () => RetainedUserTurnRequest,
): Promise<RetainedUserTurnRequest | undefined> {
  const database = await openPhaseNews(source)
  try {
    return database.transaction(() => {
      const retained = database.query<{ request: string }, [string, number, string, number]>(`
        SELECT request FROM managed_acceptance
        WHERE claim_token = ? AND generation <= ? AND message_id = ? AND attempt = ?
      `).get(source.claimToken, source.generation, messageId, attempt)
      if (retained !== null) return RetainedAcceptRequest.parse(JSON.parse(retained.request))
      if (create === undefined) return undefined
      const request = create()
      const wait = database.query<{ sequence: number; id: string | null }, [string, number]>(activeWait)
        .get(source.claimToken, source.generation)
      database.run(`
        INSERT INTO managed_acceptance (claim_token, generation, message_id, attempt, request, declaration, wait_id)
        VALUES (?, ?, ?, ?, ?, ?, ?)
      `, [
        source.claimToken, source.generation, messageId, attempt, JSON.stringify(request),
        wait?.sequence ?? null, wait?.id ?? null,
      ])
      return request
    }).immediate()
  } finally {
    database.close()
  }
}

const forgetAcceptance = `
  DELETE FROM managed_acceptance
  WHERE claim_token = ? AND generation <= ? AND message_id = ? AND attempt = ?
`

export async function forgetManagedCodexAcceptance(
  source: PhaseSource, messageId: string, attempt: number,
): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.run(forgetAcceptance, [source.claimToken, source.generation, messageId, attempt])
  } finally {
    database.close()
  }
}

/** Reserve a single native ID and wait target for a person's accepted message before staging it. */
export async function prepareManagedCodexHandoff(
  source: PhaseSource,
  inbox: string,
  entry: string,
  item: { readonly dispatchMessageId: string; readonly content: string; readonly eventId?: string },
  acceptedAttempt?: number,
): Promise<ManagedCodexHandoff> {
  const database = await openPhaseNews(source)
  try {
    const lookup = database.query<ManagedCodexHandoff, [string, number, string]>(
      `${managedHandoffs} AND native.message_id = ?`,
    )
    return database.transaction(() => {
      const already = lookup.get(source.claimToken, source.generation, item.dispatchMessageId)
      const acceptanceKey = acceptedAttempt === undefined
        ? undefined
        : [source.claimToken, source.generation, item.dispatchMessageId, acceptedAttempt] as const
      const acceptance = acceptanceKey === undefined ? null : database.query<
        { sequence: number | null; id: string | null }, [string, number, string, number]
      >(`
        SELECT declaration AS sequence, wait_id AS id FROM managed_acceptance
        WHERE claim_token = ? AND generation <= ? AND message_id = ? AND attempt = ?
      `).get(...acceptanceKey)
      if (acceptanceKey !== undefined) database.run(forgetAcceptance, [...acceptanceKey])
      if (already !== null) return already
      if (acceptanceKey !== undefined && acceptance === null) {
        throw new Error("The accepted Codex handoff has no retained Dispatch request")
      }
      const wait = acceptance ?? database
        .query<{ sequence: number; id: string | null }, [string, number]>(activeWait)
        .get(source.claimToken, source.generation)
      const row = database.query<{ sequence: number }, [string, number, string, string, number, string]>(`
        INSERT INTO phase_input (claim_token, generation, inbox, entry, take_generation, message_id)
        VALUES (?, ?, ?, ?, ?, ?) RETURNING sequence
      `).get(source.claimToken, source.generation, inbox, entry, source.generation, item.dispatchMessageId)
      if (row === null) throw new Error("The accepted Codex handoff was not recorded")
      database.run(
        `INSERT INTO managed_handoff
           (claim_token, message_id, sequence, client_id, content, event_id, declaration, wait_id)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
        [
          source.claimToken, item.dispatchMessageId, row.sequence, Bun.randomUUIDv7(),
          item.content, item.eventId ?? null, wait?.sequence ?? null, wait?.id ?? null,
        ],
      )
      const stored = lookup.get(source.claimToken, source.generation, item.dispatchMessageId)
      if (stored === null) throw new Error("The accepted Codex handoff is missing")
      return stored
    }).immediate()
  } finally {
    database.close()
  }
}

export async function readManagedCodexHandoff(
  source: PhaseSource, inbox: string, entry: string,
): Promise<ManagedCodexHandoff | null> {
  const database = await openPhaseNews(source)
  try {
    return database.query<ManagedCodexHandoff, [string, number, string, string]>(
      `${managedHandoffs} AND hook.inbox = ? AND hook.entry = ?`,
    ).get(source.claimToken, source.generation, inbox, entry)
  } finally {
    database.close()
  }
}

export async function readManagedCodexHandoffByMessage(
  source: PhaseSource, messageId: string,
): Promise<ManagedCodexHandoff | null> {
  const database = await openPhaseNews(source)
  try {
    return database.query<ManagedCodexHandoff, [string, number, string]>(
      `${managedHandoffs} AND native.message_id = ?`,
    ).get(source.claimToken, source.generation, messageId)
  } finally {
    database.close()
  }
}

export async function readManagedCodexHandoffByClient(
  source: PhaseSource, clientId: string,
): Promise<ManagedCodexHandoff | null> {
  const database = await openPhaseNews(source)
  try {
    return database.query<ManagedCodexHandoff, [string, number, string]>(
      `${managedHandoffs} AND native.client_id = ?`,
    ).get(source.claimToken, source.generation, clientId)
  } finally {
    database.close()
  }
}

/** Project an authenticated native consumption onto the accepted Dispatch message. */
export async function recordManagedCodexNativeTake(source: PhaseSource, clientId: string): Promise<void> {
  const handoff = await readManagedCodexHandoffByClient(source, clientId)
  if (handoff === null) return
  await acceptManagedCodexAdmission(source, clientId)
  await recordTakenMessage(dirname(dirname(handoff.inbox)), {
    sessionId: source.sessionID,
    messageId: handoff.messageId,
  })
}

export async function readPreparedCodexHandoffs(
  source: PhaseSource, inbox: string,
): Promise<ManagedCodexHandoff[]> {
  const database = await openPhaseNews(source)
  try {
    return database.query<ManagedCodexHandoff, [string, number, string]>(`
      ${managedHandoffs} AND hook.inbox = ? AND native.admission = 'prepared'
        AND hook.host_confirmed = 0 AND hook.reservation IS NULL AND hook.settled = 0
      ORDER BY hook.sequence
    `).all(source.claimToken, source.generation, inbox)
  } finally {
    database.close()
  }
}

export async function attemptManagedCodexAdmission(
  source: PhaseSource, clientId: string, prepare: () => Promise<void>,
): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.exec("BEGIN IMMEDIATE")
    const attempt = database.run(`
      UPDATE managed_handoff SET admission = 'attempted'
      WHERE claim_token = ? AND client_id = ? AND admission = 'prepared'
        AND sequence IN (SELECT sequence FROM phase_input WHERE generation <= ?
          AND settled = 0 AND host_confirmed = 0 AND reservation IS NULL)
    `, [source.claimToken, clientId, source.generation])
    if (attempt.changes !== 1) throw new Error("The managed Codex input cannot begin a new queue attempt")
    // A crash during receipt setup rolls back the attempt before any queue add could be sent.
    await prepare()
    database.exec("COMMIT")
  } finally {
    if (database.inTransaction) database.exec("ROLLBACK")
    database.close()
  }
}

export async function retryManagedCodexAdmission(source: PhaseSource, clientId: string): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.run(`
      UPDATE managed_handoff SET admission = 'prepared'
      WHERE claim_token = ? AND client_id = ? AND admission = 'attempted'
        AND sequence IN (SELECT sequence FROM phase_input WHERE generation <= ?
          AND settled = 0 AND host_confirmed = 0)
    `, [source.claimToken, clientId, source.generation])
  } finally {
    database.close()
  }
}

export async function acceptManagedCodexAdmission(source: PhaseSource, clientId: string): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.transaction(() => {
      database.run(`
        UPDATE managed_handoff SET admission = 'accepted'
        WHERE claim_token = ? AND client_id = ? AND admission = 'attempted'
          AND sequence IN (SELECT sequence FROM phase_input WHERE generation <= ? AND host_confirmed = 0)
      `, [source.claimToken, clientId, source.generation])
      database.run(`
        UPDATE phase_input SET settled = 1
        WHERE sequence IN (SELECT sequence FROM managed_handoff
          WHERE claim_token = ? AND client_id = ? AND admission = 'accepted')
      `, [source.claimToken, clientId])
    })()
  } finally {
    database.close()
  }
}

export async function prepareCodexHookNews(
  source: PhaseSource,
  inbox: string,
  entry: string,
  take?: { readonly messageId: string; readonly turnId?: string; readonly reservation: string },
): Promise<boolean> {
  const database = await openPhaseNews(source)
  try {
    return database.transaction(() => {
      const result = database.run(
        `INSERT INTO phase_input (claim_token, generation, inbox, entry, take_generation, message_id, turn_id, reservation)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?)
         ON CONFLICT (claim_token, inbox, entry) DO UPDATE SET take_generation = excluded.take_generation,
           turn_id = excluded.turn_id, reservation = excluded.reservation,
           message_id = COALESCE(excluded.message_id, phase_input.message_id)
         WHERE phase_input.settled = 0 AND phase_input.host_confirmed = 0
           AND phase_input.reservation IS NULL AND phase_input.take_generation <= excluded.take_generation
           AND NOT EXISTS (SELECT 1 FROM managed_handoff
             WHERE sequence = phase_input.sequence AND admission <> 'prepared')`,
        [
          source.claimToken, source.generation, inbox, entry, source.generation,
          take?.messageId ?? null, take?.turnId ?? null, take?.reservation ?? null,
        ],
      )
      if (result.changes !== 1) return false
      if (take !== undefined) {
        database.run(`
          UPDATE managed_handoff SET hook_declaration = COALESCE(declaration, (
            SELECT MAX(sequence) FROM phase_input WHERE claim_token = ? AND generation <= ?
              AND waiting_on IS NOT NULL AND settled = 0
          ))
          WHERE sequence IN (SELECT sequence FROM phase_input WHERE claim_token = ?
            AND inbox = ? AND entry = ?)
        `, [source.claimToken, source.generation, source.claimToken, inbox, entry])
      }
      return true
    }).immediate()
  } finally {
    database.close()
  }
}

export async function releaseCodexHookTake(
  source: PhaseSource, inbox: string, entry: string, reservation: string,
): Promise<void> {
  const database = await openPhaseNews(source)
  try {
    database.run(
      `UPDATE phase_input SET reservation = NULL, output_digest = NULL, update_mark = NULL
       WHERE claim_token = ? AND take_generation <= ? AND inbox = ? AND entry = ?
         AND reservation = ? AND host_confirmed = 0`,
      [source.claimToken, source.generation, inbox, entry, reservation],
    )
  } finally {
    database.close()
  }
}

export async function completeCodexHookOutput(
  source: PhaseSource, inbox: string, entries: readonly string[], digest: string, reservation: string,
  updateMark?: string,
): Promise<void> {
  if (entries.length === 0) return
  const database = await openPhaseNews(source)
  try {
    const complete = database.query<unknown, [string, string | null, string, number, string, string, string]>(`
      UPDATE phase_input SET output_digest = ?, update_mark = ?
      WHERE claim_token = ? AND take_generation = ? AND inbox = ? AND entry = ? AND reservation = ?
    `)
    database.transaction(() => {
      for (const entry of entries) {
        if (complete.run(digest, updateMark ?? null, source.claimToken, source.generation, inbox, entry, reservation).changes !== 1) {
          throw new Error("The Codex hook output receipt is missing")
        }
      }
    })()
  } finally {
    database.close()
  }
}

export async function hasConfirmedCodexHookTake(
  home: string, sessionID: string, inbox: string, entry: string,
): Promise<boolean> {
  const database = await openPhaseNews({ home, sessionID })
  try {
    return database.query<unknown, [string, string]>(`
      SELECT 1 FROM phase_input WHERE inbox = ? AND entry = ? AND host_confirmed = 1
    `).get(inbox, entry) !== null
  } finally {
    database.close()
  }
}

export async function confirmCodexHookTake(source: PhaseSource, receipt: HookNews): Promise<boolean> {
  const database = await openPhaseNews(source)
  try {
    const result = database.run(
      `UPDATE phase_input SET host_confirmed = 1
       WHERE claim_token = ? AND sequence = ? AND reservation = ? AND output_digest = ?`,
      [source.claimToken, receipt.sequence, receipt.reservation, receipt.outputDigest],
    )
    return result.changes === 1
  } finally {
    database.close()
  }
}

export interface HookNews {
  readonly sequence: number
  readonly inbox: string
  readonly entry: string
  readonly outputDigest: string | null
  readonly updateMark: string | null
  readonly reservation: string | null
  readonly hostConfirmed: number
  readonly generation: number
  readonly messageId: string | null
  readonly turnId: string | null
  readonly declaration: number | null
  readonly waitId: string | null
}

export async function readCodexPhaseNews(source: PhaseSource, includeHookTakes: boolean) {
  const database = await openPhaseNews(source)
  try {
    const wait = database.query<CodexWaitDeclaration, [string, number]>(`
      SELECT sequence, wait_id AS id, settled AS refused, waiting_on AS waitingOn, wake_at AS wakeAt FROM phase_input
      WHERE claim_token = ? AND generation <= ? AND waiting_on IS NOT NULL AND settled = 0
      ORDER BY generation DESC, sequence DESC LIMIT 1
    `).get(source.claimToken, source.generation)
    if (!includeHookTakes) return { wait, hooks: [] }
    const hooks = database.query<HookNews, [string, number]>(`
      SELECT hook.sequence, hook.inbox, hook.entry, hook.output_digest AS outputDigest,
        hook.update_mark AS updateMark,
        hook.reservation, hook.host_confirmed AS hostConfirmed,
        hook.take_generation AS generation, hook.message_id AS messageId, hook.turn_id AS turnId,
        declared.sequence AS declaration, declared.wait_id AS waitId
      FROM phase_input AS hook
      LEFT JOIN managed_handoff AS native ON native.sequence = hook.sequence
      LEFT JOIN phase_input AS declared ON declared.sequence = COALESCE(native.hook_declaration, (
        SELECT prior.sequence FROM phase_input AS prior
        WHERE prior.claim_token = hook.claim_token AND prior.generation <= hook.generation
          AND prior.sequence < hook.sequence AND prior.waiting_on IS NOT NULL
          AND prior.settled = 0
        ORDER BY prior.generation DESC, prior.sequence DESC LIMIT 1
      ))
      WHERE hook.claim_token = ? AND hook.generation <= ? AND hook.entry IS NOT NULL AND hook.settled = 0
      ORDER BY hook.sequence
    `).all(source.claimToken, source.generation)
    return { wait, hooks }
  } finally {
    database.close()
  }
}

export async function hasPendingCodexHookTake(
  source: PhaseSource, inbox: string, entry: string,
): Promise<boolean> {
  const database = await openPhaseNews(source)
  try {
    return database.query<unknown, [string, number, string, string]>(`
      SELECT 1 FROM phase_input WHERE claim_token = ? AND generation <= ?
        AND inbox = ? AND entry = ? AND settled = 0
    `).get(source.claimToken, source.generation, inbox, entry) !== null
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

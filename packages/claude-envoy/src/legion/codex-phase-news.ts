import { Database } from "bun:sqlite"
import { createHash } from "node:crypto"
import {
  closeSync,
  constants,
  existsSync,
  fstatSync,
  fsyncSync,
  openSync,
  readSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs"
import { lstat, mkdir } from "node:fs/promises"
import { dirname, isAbsolute, join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import type { RetainedUserTurnRequest } from "@legion/pi-shared/accept-user-turn"
import { z } from "zod"
import { recordCodexTake, retryHookTake } from "../codex/codex-inbox"
import { threadIdShape } from "../codex/codex-thread-id"
import { withStagedStateFile } from "../session-state"

const JOURNAL_BUSY_MS = 500
const JOURNAL_RETRY_MS = 50
export const JOURNAL_PAUSE_MS = 5

export function codexPhaseNewsDirectory(home: string, threadId: string): string {
  if (!isAbsolute(home) || !threadIdShape(threadId)) {
    throw new Error("Codex phase news requires the native parent thread and home")
  }
  return join(home, ".legion-phase-news", threadId)
}

const reminderFile = (home: string, threadId: string, clientId: string): string =>
  join(codexPhaseNewsDirectory(home, threadId), `reminder-${clientId}.json`)

export function recordCodexReminder(home: string, threadId: string, clientId: string): void {
  writeFileSync(reminderFile(home, threadId, clientId), "{}", { mode: 0o600 })
}

export function isCodexReminder(home: string, threadId: string, clientId: string): boolean {
  return existsSync(reminderFile(home, threadId, clientId))
}

export interface PhaseSource {
  readonly home: string
  readonly sessionID: string
  readonly claimToken: string
  readonly generation: number
  readonly retryLockedUntil: AbortSignal
}

export function writeCodexObservedWait(source: PhaseSource, waitId: string | undefined): void {
  const path = observedWaitFile(source)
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

function observedWaitFile(source: PhaseSource): string {
  return join(
    codexPhaseNewsDirectory(source.home, source.sessionID),
    `observed-wait-${source.generation}`,
  )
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

function addHandoffAttempt(database: Database): void {
  const column = database.query(
    "SELECT 1 FROM pragma_table_info('managed_handoff') WHERE name = 'attempt'",
  )
  if (column.get() !== null) return
  database
    .transaction(() => {
      if (column.get() !== null) return
      database.run("ALTER TABLE managed_handoff ADD COLUMN attempt INTEGER")
    })
    .immediate()
}

async function openPhaseNews(source: Pick<PhaseSource, "home" | "sessionID">): Promise<Database> {
  const directory = codexPhaseNewsDirectory(source.home, source.sessionID)
  await privateDirectory(dirname(directory))
  await privateDirectory(directory)
  const path = join(directory, "phase-inputs.sqlite")
  try {
    closeSync(openSync(path, "wx", 0o600))
  } catch (error) {
    if (!hasErrnoCode(error, "EEXIST")) throw error
  }
  const info = await lstat(path)
  if (!info.isFile() || (info.mode & 0o777) !== 0o600 || info.uid !== process.getuid?.()) {
    throw new Error("The Codex phase inputs must be a private file owned by the worker")
  }
  const database = new Database(path, { strict: true })
  try {
    database.exec(`
      PRAGMA busy_timeout = ${JOURNAL_BUSY_MS};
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
        attempt INTEGER,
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
      CREATE TABLE IF NOT EXISTS hook_wait_target (
        sequence INTEGER PRIMARY KEY,
        declaration INTEGER,
        observed_wait_id TEXT,
        taken INTEGER NOT NULL DEFAULT 0
      );
      CREATE TABLE IF NOT EXISTS wait_publication (
        sequence INTEGER PRIMARY KEY,
        predecessor INTEGER CHECK (predecessor < sequence)
      );
      CREATE TABLE IF NOT EXISTS retired_wait (
        claim_token TEXT NOT NULL,
        wait_id TEXT NOT NULL,
        PRIMARY KEY (claim_token, wait_id)
      );
    `)
    addHandoffAttempt(database)
    return database
  } catch (error) {
    database.close()
    throw error
  }
}

type JournalSource = Pick<PhaseSource, "home" | "sessionID" | "retryLockedUntil">

async function withPhaseNews<T>(
  source: JournalSource,
  transaction: (database: Database) => T | Promise<T>,
): Promise<T> {
  for (;;) {
    try {
      const database = await openPhaseNews(source)
      try {
        return await transaction(database)
      } finally {
        if (database.inTransaction) database.exec("ROLLBACK")
        database.close()
      }
    } catch (error) {
      if (!hasErrnoCode(error, "SQLITE_BUSY") || source.retryLockedUntil.aborted) throw error
    }
    await delay(JOURNAL_RETRY_MS)
  }
}

export interface CodexWaitDeclaration {
  readonly sequence: number
  readonly id: string | null
  readonly refused: number
  readonly retired: number
  readonly waitingOn: string
  readonly wakeAt: string
}

export async function prepareCodexWait(
  source: PhaseSource,
  wait: { readonly waitingOn: string; readonly wakeAt: string },
): Promise<number> {
  const receipt = await withPhaseNews(source, (database) => {
    return database
      .query<{ sequence: number }, [string, number, string, string]>(`
      INSERT INTO phase_input (claim_token, generation, waiting_on, wake_at)
      VALUES (?, ?, ?, ?) RETURNING sequence
    `)
      .get(source.claimToken, source.generation, wait.waitingOn.trim(), wait.wakeAt)
  })
  if (receipt === null) throw new Error("The Codex wait declaration receipt was not written")
  await publishWaitSubmission(source, receipt.sequence)
  return receipt.sequence
}

function waitDeclarationFence(source: PhaseSource): string {
  return join(codexPhaseNewsDirectory(source.home, source.sessionID), "wait-declaration-sequence")
}

function readPrivateWaitMark(path: string, limit: number): string | undefined {
  let file: number
  try {
    file = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK)
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
  try {
    const info = fstatSync(file)
    if (
      !info.isFile() ||
      (info.mode & 0o777) !== 0o600 ||
      info.uid !== process.getuid?.() ||
      info.size > limit
    ) {
      throw new Error("The Codex wait mark must be a small private worker file")
    }
    const bytes = Buffer.alloc(limit + 1)
    const size = readSync(file, bytes, 0, bytes.length, 0)
    if (size !== info.size) throw new Error("The Codex wait mark was not read in full")
    return bytes.toString("utf8", 0, size)
  } finally {
    closeSync(file)
  }
}

function readPublishedWaitSequence(fence: string): number | undefined {
  const text = readPrivateWaitMark(fence, 16)
  if (text === undefined) return undefined
  const sequence = Number(text)
  if (!Number.isSafeInteger(sequence) || sequence < 1 || String(sequence) !== text) {
    throw new Error("The Codex wait declaration fence is not a positive sequence")
  }
  return sequence
}

async function publishWaitSubmission(source: PhaseSource, sequence: number): Promise<void> {
  const fence = waitDeclarationFence(source)
  const predecessor = await withPhaseNews(source, (database) => {
    database.exec("BEGIN IMMEDIATE")
    const published = readPublishedWaitSequence(fence)
    if (published !== undefined) {
      const prior = database
        .query<{ generation: number }, [string, number]>(`
        SELECT generation FROM phase_input WHERE claim_token = ? AND sequence = ? AND waiting_on IS NOT NULL
      `)
        .get(source.claimToken, published)
      if (prior === null || prior.generation > source.generation || published >= sequence) {
        throw new Error("The Codex wait submission has been superseded")
      }
    }
    database.run("INSERT INTO wait_publication (sequence, predecessor) VALUES (?, ?)", [
      sequence,
      published ?? null,
    ])
    database.exec("COMMIT")
    return published
  })

  // Once the bridge can see the intent, its predecessor must already survive a crash.
  await withStagedStateFile(fence, String(sequence), (place) =>
    withPhaseNews(source, (database) => {
      database.exec("BEGIN IMMEDIATE")
      if (readPublishedWaitSequence(fence) !== predecessor) {
        throw new Error("The Codex wait submission has been superseded")
      }
      place()
      for (const path of [fence, dirname(fence)]) {
        const file = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW)
        try {
          fsyncSync(file)
        } finally {
          closeSync(file)
        }
      }
    }),
  )
}

function readWaitDeclaration(
  database: Database,
  source: PhaseSource,
  sequence: number,
): CodexWaitDeclaration | null {
  return database
    .query<CodexWaitDeclaration, [string, number, number]>(`
    SELECT input.sequence, input.wait_id AS id, input.settled AS refused,
      input.waiting_on AS waitingOn, input.wake_at AS wakeAt, (retired.wait_id IS NOT NULL) AS retired
    FROM phase_input AS input
    LEFT JOIN retired_wait AS retired ON retired.claim_token = input.claim_token
      AND retired.wait_id = input.wait_id
    WHERE input.claim_token = ? AND input.generation <= ? AND input.sequence = ? AND input.waiting_on IS NOT NULL
  `)
    .get(source.claimToken, source.generation, sequence)
}

function readPublishedPredecessor(
  database: Database,
  source: PhaseSource,
  sequence: number,
): CodexWaitDeclaration | null | undefined {
  const row = database
    .query<{ predecessor: number | null }, [number]>(`
    SELECT predecessor FROM wait_publication WHERE sequence = ?
  `)
    .get(sequence)
  if (row === null) return undefined
  return row.predecessor === null
    ? null
    : (readWaitDeclaration(database, source, row.predecessor) ?? undefined)
}

export async function readCodexWait(
  source: PhaseSource,
  sequence: number,
): Promise<CodexWaitDeclaration | null> {
  return withPhaseNews(source, (database) => {
    return readWaitDeclaration(database, source, sequence)
  })
}

export async function readPriorCodexWait(
  source: PhaseSource,
  sequence: number,
): Promise<CodexWaitDeclaration | null | undefined> {
  return withPhaseNews(source, (database) => {
    return readPublishedPredecessor(database, source, sequence)
  })
}

export async function refuseCodexWait(source: PhaseSource, sequence: number): Promise<void> {
  return withPhaseNews(source, (database) => {
    database.run(
      `UPDATE phase_input SET settled = 1
       WHERE claim_token = ? AND generation = ? AND sequence = ? AND waiting_on IS NOT NULL AND wait_id IS NULL`,
      [source.claimToken, source.generation, sequence],
    )
  })
}

export async function confirmCodexWait(
  source: PhaseSource,
  sequence: number,
  waitId: string,
  wakeAt: string,
  onlyUnconfirmed = false,
): Promise<boolean> {
  return withPhaseNews(source, (database) => {
    const result = database.run(
      `UPDATE phase_input SET wait_id = ?, wake_at = ?
       WHERE claim_token = ? AND generation <= ? AND sequence = ? AND waiting_on IS NOT NULL AND settled = 0
         AND (wait_id IS NULL OR (? = 0 AND wait_id = ?))`,
      [
        waitId,
        wakeAt,
        source.claimToken,
        source.generation,
        sequence,
        Number(onlyUnconfirmed),
        waitId,
      ],
    )
    if (!onlyUnconfirmed && result.changes !== 1) {
      throw new Error("The Codex wait declaration receipt is missing")
    }
    return result.changes === 1
  })
}

export async function hasCompetingCodexWait(
  source: PhaseSource,
  declaration: CodexWaitDeclaration,
  reportedId: string,
): Promise<boolean> {
  return withPhaseNews(source, (database) => {
    const frontier = readPublishedWaitSequence(waitDeclarationFence(source)) ?? declaration.sequence
    // A missing predecessor link leaves only older legacy declarations ambiguous.
    const candidates = database
      .query<
        { id: string | null; wakeAt: string },
        [number, string, number, number, string, string]
      >(`
      WITH RECURSIVE published(sequence) AS (
        VALUES (?)
        UNION ALL
        SELECT link.predecessor FROM wait_publication AS link
        JOIN published ON published.sequence = link.sequence
        WHERE link.predecessor IS NOT NULL
      )
      SELECT wait_id AS id, wake_at AS wakeAt FROM phase_input
      WHERE claim_token = ? AND generation <= ? AND sequence <> ? AND waiting_on = ? AND settled = 0
        AND (wait_id = ? OR (wait_id IS NULL AND (
          sequence IN (SELECT sequence FROM published)
          OR EXISTS (
            SELECT 1 FROM published LEFT JOIN wait_publication AS link USING (sequence)
            WHERE link.sequence IS NULL AND phase_input.sequence < published.sequence
          )
        )))
    `)
      .all(
        frontier,
        source.claimToken,
        source.generation,
        declaration.sequence,
        declaration.waitingOn,
        reportedId,
      )
    return candidates.some(
      ({ id, wakeAt }) =>
        id === reportedId || Date.parse(wakeAt) === Date.parse(declaration.wakeAt),
    )
  })
}

export function codexHookContextDigest(context: string): string {
  return createHash("sha256")
    .update(context.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, ""))
    .digest("hex")
}

export interface ManagedCodexHandoff {
  readonly inbox: string
  readonly entry: string
  readonly clientId: string
  readonly messageId: string
  readonly attempt: number | null
  readonly content: string
  readonly eventId: string | null
  readonly declaration: number | null
  readonly waitId: string | null
  readonly hookTargetCaptured: number
  readonly generation: number
  readonly admission: "prepared" | "attempted" | "accepted"
  readonly hostConfirmed: number
  readonly reservation: string | null
}

const managedHandoffs = `
  SELECT hook.inbox, hook.entry, hook.generation, hook.host_confirmed AS hostConfirmed,
    native.client_id AS clientId, native.message_id AS messageId, native.attempt, native.content,
    native.event_id AS eventId, native.admission, hook.reservation,
    (target.sequence IS NOT NULL) AS hookTargetCaptured,
    CASE WHEN target.sequence IS NULL THEN native.declaration ELSE target.declaration END AS declaration,
    CASE WHEN target.sequence IS NULL THEN native.wait_id
      ELSE COALESCE(declared.wait_id, target.observed_wait_id) END AS waitId
  FROM managed_handoff AS native JOIN phase_input AS hook ON hook.sequence = native.sequence
  LEFT JOIN hook_wait_target AS target ON target.sequence = hook.sequence AND target.taken = 1
  LEFT JOIN phase_input AS declared ON declared.sequence = target.declaration
  WHERE native.claim_token = ? AND hook.generation <= ?
`

const RetainedAcceptRequest = z.strictObject({
  key: z.uuid(),
  proof: z.string().optional(),
  timing: z
    .strictObject({
      envoy_stored_at: z.string(),
      plugin_receipt_to_accept_ms: z.number().nonnegative(),
    })
    .optional(),
})

function readPublishedWait(
  database: Database,
  source: PhaseSource,
  published: number | undefined,
): CodexWaitDeclaration | null {
  if (published === undefined) return null
  let wait = readWaitDeclaration(database, source, published)
  if (wait === null) throw new Error("The published Codex wait has no matching declaration")
  while (wait?.refused) {
    const prior = readPublishedPredecessor(database, source, wait.sequence)
    if (prior === undefined) break
    wait = prior
  }
  return wait?.retired ? null : wait
}

export async function readCodexWaitBeforeOwed(source: PhaseSource) {
  return withPhaseNews(source, (database) => {
    return database.transaction(() => {
      const publication = readPublishedWaitSequence(waitDeclarationFence(source))
      const wait = readPublishedWait(database, source, publication)
      // An unresolved submission remains the input target while its predecessor may still stand.
      let confirmed = wait
      while (confirmed !== null && confirmed.id === null) {
        confirmed = readPublishedPredecessor(database, source, confirmed.sequence) ?? null
      }
      return { publication, wait, confirmedId: confirmed?.retired ? null : (confirmed?.id ?? null) }
    })()
  })
}

export async function retireCodexWait(
  source: PhaseSource,
  waitId: string,
  signal?: AbortSignal,
): Promise<void> {
  return withPhaseNews(source, (database) => {
    if (signal?.aborted) return
    database.run(
      "INSERT INTO retired_wait (claim_token, wait_id) VALUES (?, ?) ON CONFLICT DO NOTHING",
      [source.claimToken, waitId],
    )
  })
}

export async function retainManagedCodexAcceptance(
  source: PhaseSource,
  messageId: string,
  attempt: number,
  create?: () => RetainedUserTurnRequest,
): Promise<RetainedUserTurnRequest | undefined> {
  return withPhaseNews(source, (database) => {
    return database
      .transaction(() => {
        const retained = database
          .query<{ request: string }, [string, number, string, number]>(`
        SELECT request FROM managed_acceptance
        WHERE claim_token = ? AND generation <= ? AND message_id = ? AND attempt = ?
      `)
          .get(source.claimToken, source.generation, messageId, attempt)
        if (retained !== null) return RetainedAcceptRequest.parse(JSON.parse(retained.request))
        if (create === undefined) return undefined
        const request = create()
        const wait = readPublishedWait(
          database,
          source,
          readPublishedWaitSequence(waitDeclarationFence(source)),
        )
        database.run(
          `
        INSERT INTO managed_acceptance (claim_token, generation, message_id, attempt, request, declaration, wait_id)
        VALUES (?, ?, ?, ?, ?, ?, ?)
      `,
          [
            source.claimToken,
            source.generation,
            messageId,
            attempt,
            JSON.stringify(request),
            wait?.sequence ?? null,
            wait?.id ?? null,
          ],
        )
        return request
      })
      .exclusive()
  })
}

const forgetAcceptance = `
  DELETE FROM managed_acceptance
  WHERE claim_token = ? AND generation <= ? AND message_id = ? AND attempt = ?
`

export async function forgetManagedCodexAcceptance(
  source: PhaseSource,
  messageId: string,
  attempt: number,
): Promise<void> {
  return withPhaseNews(source, (database) => {
    database.run(forgetAcceptance, [source.claimToken, source.generation, messageId, attempt])
  })
}

/** Reserve a single native ID and wait target for a person's accepted message before staging it. */
export async function prepareManagedCodexHandoff(
  source: PhaseSource,
  inbox: string,
  entry: string,
  item: {
    readonly dispatchMessageId: string
    readonly dispatchAttempt?: number
    readonly content: string
    readonly eventId?: string
  },
  acceptedAttempt?: number,
): Promise<ManagedCodexHandoff> {
  return withPhaseNews(source, (database) => {
    const lookup = database.query<ManagedCodexHandoff, [string, number, string]>(
      `${managedHandoffs} AND native.message_id = ?`,
    )
    return database
      .transaction(() => {
        const already = lookup.get(source.claimToken, source.generation, item.dispatchMessageId)
        const acceptanceKey =
          acceptedAttempt === undefined
            ? undefined
            : ([
                source.claimToken,
                source.generation,
                item.dispatchMessageId,
                acceptedAttempt,
              ] as const)
        const acceptance =
          acceptanceKey === undefined
            ? null
            : database
                .query<
                  { sequence: number | null; id: string | null },
                  [string, number, string, number]
                >(`
        SELECT declaration AS sequence, wait_id AS id FROM managed_acceptance
        WHERE claim_token = ? AND generation <= ? AND message_id = ? AND attempt = ?
      `)
                .get(...acceptanceKey)
        if (acceptanceKey !== undefined) database.run(forgetAcceptance, [...acceptanceKey])
        if (already !== null) return already
        if (acceptanceKey !== undefined && acceptance === null) {
          throw new Error("The accepted Codex handoff has no retained Dispatch request")
        }
        const wait =
          acceptance ??
          readPublishedWait(
            database,
            source,
            readPublishedWaitSequence(waitDeclarationFence(source)),
          )
        const row = database
          .query<{ sequence: number }, [string, number, string, string, number, string]>(`
        INSERT INTO phase_input (claim_token, generation, inbox, entry, take_generation, message_id)
        VALUES (?, ?, ?, ?, ?, ?) RETURNING sequence
      `)
          .get(
            source.claimToken,
            source.generation,
            inbox,
            entry,
            source.generation,
            item.dispatchMessageId,
          )
        if (row === null) throw new Error("The accepted Codex handoff was not recorded")
        database.run(
          `INSERT INTO managed_handoff
           (claim_token, message_id, attempt, sequence, client_id, content, event_id, declaration, wait_id)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
          [
            source.claimToken,
            item.dispatchMessageId,
            item.dispatchAttempt ?? null,
            row.sequence,
            Bun.randomUUIDv7(),
            item.content,
            item.eventId ?? null,
            wait?.sequence ?? null,
            wait?.id ?? null,
          ],
        )
        const stored = lookup.get(source.claimToken, source.generation, item.dispatchMessageId)
        if (stored === null) throw new Error("The accepted Codex handoff is missing")
        return stored
      })
      .immediate()
  })
}

export async function readManagedCodexHandoff(
  source: PhaseSource,
  inbox: string,
  entry: string,
): Promise<ManagedCodexHandoff | null> {
  return withPhaseNews(source, (database) => {
    return database
      .query<ManagedCodexHandoff, [string, number, string, string]>(
        `${managedHandoffs} AND hook.inbox = ? AND hook.entry = ?`,
      )
      .get(source.claimToken, source.generation, inbox, entry)
  })
}

export async function readManagedCodexHandoffsOf(
  source: PhaseSource,
  message: { readonly messageId: string | undefined; readonly eventId: string | undefined },
): Promise<readonly ManagedCodexHandoff[]> {
  const { messageId = null, eventId = null } = message
  return withPhaseNews(source, (database) => {
    return database
      .query<ManagedCodexHandoff, [string, number, string | null, string | null]>(
        `${managedHandoffs} AND (native.message_id = ? OR native.event_id = ?) ORDER BY native.sequence`,
      )
      .all(source.claimToken, source.generation, messageId, eventId)
  })
}

export async function readManagedCodexHandoffByClient(
  source: PhaseSource,
  clientId: string,
): Promise<ManagedCodexHandoff | null> {
  return withPhaseNews(source, (database) => {
    return database
      .query<ManagedCodexHandoff, [string, number, string]>(
        `${managedHandoffs} AND native.client_id = ?`,
      )
      .get(source.claimToken, source.generation, clientId)
  })
}

/** Project an authenticated native consumption onto the accepted Dispatch message. */
export async function recordManagedCodexNativeTake(
  source: PhaseSource,
  clientId: string,
): Promise<void> {
  const handoff = await readManagedCodexHandoffByClient(source, clientId)
  if (handoff === null) return
  await acceptManagedCodexAdmission(source, clientId)
  await recordCodexTake(dirname(dirname(handoff.inbox)), {
    sessionId: source.sessionID,
    messageId: handoff.messageId,
  })
}

export async function readPreparedCodexHandoffs(
  source: PhaseSource,
  inbox: string,
): Promise<ManagedCodexHandoff[]> {
  return withPhaseNews(source, (database) => {
    return database
      .query<ManagedCodexHandoff, [string, number, string]>(`
      ${managedHandoffs} AND hook.inbox = ? AND native.admission = 'prepared'
        AND hook.host_confirmed = 0 AND hook.settled = 0
      ORDER BY hook.sequence
    `)
      .all(source.claimToken, source.generation, inbox)
  })
}

export async function attemptManagedCodexAdmission(
  source: PhaseSource,
  clientId: string,
  requireOpen: () => undefined,
  place: () => undefined,
): Promise<void> {
  return withPhaseNews(source, async (database) => {
    await delay(JOURNAL_PAUSE_MS)
    requireOpen()
    database.exec("PRAGMA busy_timeout = 0")
    database.exec("BEGIN EXCLUSIVE")
    const attempt = database.run(
      `
      UPDATE managed_handoff SET admission = 'attempted'
      WHERE claim_token = ? AND client_id = ? AND admission = 'prepared'
        AND sequence IN (SELECT sequence FROM phase_input WHERE generation <= ?
          AND settled = 0 AND host_confirmed = 0 AND reservation IS NULL)
    `,
      [source.claimToken, clientId, source.generation],
    )
    if (attempt.changes !== 1)
      throw new Error("The managed Codex input cannot begin a new queue attempt")
    // A crash during receipt setup rolls back the attempt before any queue add could be sent.
    place()
    database.exec("COMMIT")
  })
}

export async function retryManagedCodexAdmission(
  source: PhaseSource,
  clientId: string,
): Promise<void> {
  return withPhaseNews(source, (database) => {
    database.transaction(() => {
      database.run(
        `
        UPDATE phase_input SET settled = 0
        WHERE generation <= ? AND host_confirmed = 0
          AND sequence IN (SELECT sequence FROM managed_handoff
            WHERE claim_token = ? AND client_id = ?)
      `,
        [source.generation, source.claimToken, clientId],
      )
      database.run(
        `
        UPDATE managed_handoff SET admission = 'prepared'
        WHERE claim_token = ? AND client_id = ? AND admission <> 'prepared'
          AND sequence IN (SELECT sequence FROM phase_input
            WHERE generation <= ? AND host_confirmed = 0)
      `,
        [source.claimToken, clientId, source.generation],
      )
    })()
  })
}

export async function acceptManagedCodexAdmission(
  source: PhaseSource,
  clientId: string,
): Promise<void> {
  return withPhaseNews(source, (database) => {
    database.transaction(() => {
      database.run(
        `
        UPDATE managed_handoff SET admission = 'accepted'
        WHERE claim_token = ? AND client_id = ? AND admission = 'attempted'
          AND sequence IN (SELECT sequence FROM phase_input WHERE generation <= ? AND host_confirmed = 0)
      `,
        [source.claimToken, clientId, source.generation],
      )
      database.run(
        `
        UPDATE phase_input SET settled = 1
        WHERE sequence IN (SELECT sequence FROM managed_handoff
          WHERE claim_token = ? AND client_id = ? AND admission = 'accepted')
      `,
        [source.claimToken, clientId],
      )
    })()
  })
}

export async function prepareCodexHookNews(
  source: PhaseSource,
  inbox: string,
  entry: string,
  take?: { readonly messageId: string; readonly turnId?: string; readonly reservation: string },
): Promise<boolean> {
  return withPhaseNews(source, (database) => {
    return database
      .transaction(() => {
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
            source.claimToken,
            source.generation,
            inbox,
            entry,
            source.generation,
            take?.messageId ?? null,
            take?.turnId ?? null,
            take?.reservation ?? null,
          ],
        )
        if (result.changes !== 1) return false
        if (take === undefined) return true
        const publication = readPublishedWaitSequence(waitDeclarationFence(source))
        const wait = readPublishedWait(database, source, publication)
        const observedWaitId =
          publication === undefined
            ? readPrivateWaitMark(observedWaitFile(source), 128) || null
            : null
        database.run(
          `
        INSERT INTO hook_wait_target (sequence, declaration, observed_wait_id)
        SELECT hook.sequence, COALESCE(native.hook_declaration, native.declaration, ?),
          CASE WHEN native.hook_declaration IS NULL AND native.declaration IS NULL AND NOT EXISTS (
            SELECT 1 FROM retired_wait WHERE claim_token = hook.claim_token AND wait_id = ?
          ) THEN ? END
        FROM phase_input AS hook
        LEFT JOIN managed_handoff AS native ON native.sequence = hook.sequence
        WHERE hook.claim_token = ? AND hook.inbox = ? AND hook.entry = ?
        ON CONFLICT (sequence) DO NOTHING
      `,
          [wait?.sequence ?? null, observedWaitId, observedWaitId, source.claimToken, inbox, entry],
        )
        return true
      })
      .immediate()
  })
}

export async function releaseCodexHookTake(
  source: PhaseSource,
  inbox: string,
  entry: string,
  reservation: string,
): Promise<void> {
  return withPhaseNews(source, (database) => {
    database
      .transaction(() => {
        const row = database
          .query<{ sequence: number }, [string, number, string, string, string]>(`
        UPDATE phase_input SET reservation = NULL, output_digest = NULL, update_mark = NULL
        WHERE claim_token = ? AND take_generation <= ? AND inbox = ? AND entry = ?
          AND reservation = ? AND host_confirmed = 0
        RETURNING sequence
      `)
          .get(source.claimToken, source.generation, inbox, entry, reservation)
        if (row !== null) {
          database.run("DELETE FROM hook_wait_target WHERE sequence = ? AND taken = 0", [
            row.sequence,
          ])
        }
      })
      .immediate()
  })
}

export async function returnCodexHookTake(
  source: PhaseSource,
  inbox: string,
  entry: string,
  reservation: string,
): Promise<void> {
  await withPhaseNews(source, (database) => {
    database
      .transaction(() => {
        const take = database
          .query<{ sequence: number }, [string, number, string, string, string]>(`
        SELECT sequence FROM phase_input
        WHERE claim_token = ? AND take_generation <= ? AND inbox = ? AND entry = ?
          AND reservation = ?
      `)
          .get(source.claimToken, source.generation, inbox, entry, reservation)
        if (take === null) return
        database.run("UPDATE hook_wait_target SET taken = 1 WHERE sequence = ?", [take.sequence])
        try {
          retryHookTake(inbox, entry)
        } catch (error) {
          if (!hasErrnoCode(error, "ENOENT")) throw error
        }
        database.run(
          `UPDATE phase_input
           SET reservation = NULL, output_digest = NULL, update_mark = NULL,
               host_confirmed = 0, settled = 0
           WHERE sequence = ?`,
          [take.sequence],
        )
      })
      .immediate()
  })
}

export async function completeCodexHookOutput(
  source: PhaseSource,
  inbox: string,
  entries: readonly string[],
  digest: string,
  reservation: string,
  updateMark?: string,
): Promise<void> {
  if (entries.length === 0) return
  return withPhaseNews(source, (database) => {
    const complete = database.query<
      unknown,
      [string, string | null, string, number, string, string, string]
    >(`
      UPDATE phase_input SET output_digest = ?, update_mark = ?
      WHERE claim_token = ? AND take_generation = ? AND inbox = ? AND entry = ? AND reservation = ?
    `)
    database.transaction(() => {
      for (const entry of entries) {
        if (
          complete.run(
            digest,
            updateMark ?? null,
            source.claimToken,
            source.generation,
            inbox,
            entry,
            reservation,
          ).changes !== 1
        ) {
          throw new Error("The Codex hook output receipt is missing")
        }
      }
    })()
  })
}

export async function hasConfirmedCodexHookTake(
  source: JournalSource,
  inbox: string,
  entry: string,
): Promise<boolean> {
  return withPhaseNews(source, (database) => {
    return (
      database
        .query<unknown, [string, string]>(`
      SELECT 1 FROM phase_input WHERE inbox = ? AND entry = ? AND host_confirmed = 1
    `)
        .get(inbox, entry) !== null
    )
  })
}

export async function confirmCodexHookTake(
  source: PhaseSource,
  receipt: HookNews,
): Promise<boolean> {
  return withPhaseNews(source, (database) => {
    const result = database.run(
      `UPDATE phase_input SET host_confirmed = 1
       WHERE claim_token = ? AND sequence = ? AND reservation = ? AND output_digest IS ?`,
      [source.claimToken, receipt.sequence, receipt.reservation, receipt.outputDigest],
    )
    return result.changes === 1
  })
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
  return withPhaseNews(source, (database) => {
    const publication = readPublishedWaitSequence(waitDeclarationFence(source))
    const wait = readPublishedWait(database, source, publication)
    if (!includeHookTakes) return { publication, wait, hooks: [] }
    const hooks = database
      .query<HookNews, [string, number]>(`
      SELECT hook.sequence, hook.inbox, hook.entry, hook.output_digest AS outputDigest,
        hook.update_mark AS updateMark,
        hook.reservation, hook.host_confirmed AS hostConfirmed,
        hook.take_generation AS generation, hook.message_id AS messageId, hook.turn_id AS turnId,
        declared.sequence AS declaration, COALESCE(declared.wait_id, target.observed_wait_id) AS waitId
      FROM phase_input AS hook
      LEFT JOIN managed_handoff AS native ON native.sequence = hook.sequence
      LEFT JOIN hook_wait_target AS target ON target.sequence = hook.sequence
      LEFT JOIN phase_input AS declared ON declared.sequence = CASE
        WHEN target.sequence IS NOT NULL THEN target.declaration
        ELSE COALESCE(native.hook_declaration, native.declaration)
      END
      WHERE hook.claim_token = ? AND hook.generation <= ? AND hook.entry IS NOT NULL AND hook.settled = 0
      ORDER BY hook.sequence
    `)
      .all(source.claimToken, source.generation)
    return { publication, wait, hooks }
  })
}

export async function hasPendingCodexHookTake(
  source: PhaseSource,
  inbox: string,
  entry: string,
): Promise<boolean> {
  return withPhaseNews(source, (database) => {
    return (
      database
        .query<unknown, [string, number, string, string]>(`
      SELECT 1 FROM phase_input WHERE claim_token = ? AND generation <= ?
        AND inbox = ? AND entry = ? AND settled = 0
    `)
        .get(source.claimToken, source.generation, inbox, entry) !== null
    )
  })
}

export async function completeCodexHookNews(source: PhaseSource, receipt: HookNews): Promise<void> {
  return withPhaseNews(source, (database) => {
    database.run(
      "UPDATE phase_input SET settled = 1 WHERE claim_token = ? AND sequence = ? AND entry = ?",
      [source.claimToken, receipt.sequence, receipt.entry],
    )
  })
}

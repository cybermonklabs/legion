// What this session did with the direct messages Dispatch sent it, in one file per session id
// under `CLAUDE_PLUGIN_DATA` (INFRA-1026), beside the `replay-*.json` files and the `roles/`
// records.
//
// The Oh My Pi plugin keeps both of these in its host's transcript
// (`@legion/pi-shared/dispatch-user-turn`, `HANDLED_ATTEMPT_ENTRY`); Claude Code gives this server
// no transcript to write, so they live here:
//
//   - the attempts this session has already handled, as a card or as a turn. The accept route may
//     be asked for an attempt once, so the record goes in before Dispatch is asked, and a frame
//     naming a recorded attempt normally becomes a card with no accept call - a replay, or one
//     forged inside the accept's minute. The record has to outlive the process, because a restart
//     must not accept an attempt the process before it already spent.
//   - receipts for Dispatch-confirmed slash commands, without their text. A returned command
//     must not become a card or run again, even if the process stopped before handing it off.
//   - the Dispatch message each delivered row of the conversation is, which is what tags the row
//     on the live view's frames so a person's own message shows once rather than twice
//     (`packages/dispatch/web/src/features/agent-view/conversation.ts`). A row is recorded only
//     once it exists, which is the point of the write order the router keeps.
//
// These records are bounded, by the rule written once (`rememberBounded` and
// `rememberBoundedEntry` in `@legion/pi-shared/bounded-set`): a session that runs for weeks must
// not grow a file without end, and entries thousands of messages old no longer help.
import { lstat, readdir, rm } from "node:fs/promises"
import { join } from "node:path"
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { rememberBounded, rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
import { z } from "zod"
import { replayStateFile } from "./replay-state"
import { roleStateFile } from "./session-identity"
import {
  STATE_FILE_MAX_AGE_MS,
  sessionTitleFile,
  writeAtomicStateFile,
  writtenLongAgo,
} from "./session-state"
import { readStateFile } from "./state-file"
import { QUEUED_SUFFIX, TAKEN_SUFFIX } from "./taken-messages"

const TURNS_DIRECTORY = "turns"
/** The suffix of a session's file under `TURNS_DIRECTORY` (`userTurnStateFile`). */
const TURNS_FILE_SUFFIX = ".json"
/** Every suffix a session's entry under `TURNS_DIRECTORY` ends in: its file, and its take and
 *  queued-take directories (`./taken-messages`). */
const SESSION_ENTRY_SUFFIXES = [TURNS_FILE_SUFFIX, TAKEN_SUFFIX, QUEUED_SUFFIX] as const

/** The most handled attempts one session's file keeps, oldest dropped first. A person sends far
 *  fewer than this to one session, and an attempt this old can no longer be accepted: Dispatch
 *  accepts only an attempt a person asked for within the last minute. */
const HANDLED_ATTEMPTS_MAX = 1_000

/** The most delivered rows one session's file keeps. A read of the transcript reaches rows older
 *  than these, and takes the Dispatch message of such a row from the identity the live view kept
 *  beside the transcript when it drew the row (`./agent-stream-claude`, `ClaudeRowIdentity`'s
 *  `dispatchMessageId`). */
const DELIVERED_ROWS_MAX = 1_000

const DeliveredRowSchema = z.object({ row: z.string(), message_id: z.string() })
const CommandReceiptSchema = z.enum(["queued", "started", "answered"])
type CommandReceipt = z.infer<typeof CommandReceiptSchema>

/**
 * A session's file. The lists are oldest first, and a reader of a file written by another
 * release takes what it knows: an unknown key is left alone, and a missing one is empty.
 */
export const UserTurnStateSchema = z.object({
  handled: z.array(z.string()).default([]),
  commands: z.array(z.tuple([z.string(), CommandReceiptSchema])).default([]),
  rows: z.array(DeliveredRowSchema).default([]),
})

export type UserTurnStateFile = z.infer<typeof UserTurnStateSchema>

/** The `.json` suffix is what keeps a session id of `.` or `..` a file of the directory itself,
 *  since `encodeURIComponent` leaves a dot alone. */
export function userTurnStateFile(stateDirectory: string, sessionId: string): string {
  return join(
    stateDirectory,
    TURNS_DIRECTORY,
    `${encodeURIComponent(sessionId)}${TURNS_FILE_SUFFIX}`,
  )
}

/**
 * What a session's file holds; nothing when there is no file, which is a session that has taken
 * no direct message yet. A file that cannot be read, or holds something else, rejects, and the
 * caller then builds no router for the session id (`restoreTurns`): every message arrives as a
 * card, since a record it could not read may hold an attempt already spent.
 */
export async function readUserTurnState(file: string): Promise<UserTurnStateFile> {
  return await readStateFile(
    file,
    UserTurnStateSchema,
    { handled: [], commands: [], rows: [] },
    "holds no record of this session's turns",
  )
}

export interface UserTurnState {
  handled(key: string): boolean
  /**
   * Records the attempt `key` as handled, and resolves once the file holding it is in place. The
   * router awaits this before it asks Dispatch to accept: an attempt whose record did not reach
   * the disk must not be spent.
   */
  handle(key: string): Promise<void>
  /** The Dispatch-confirmed command this attempt names, if any. */
  command(key: string): CommandReceipt | undefined
  /** Records a confirmed command before the channel releases the next accept. */
  queueCommand(key: string): Promise<void>
  /** Waits for `guardStart`, then checks the relay, records the start and hands off without yielding. */
  startCommand(
    key: string,
    checkRecipient: () => void,
    handoff: () => void,
    guardStart: (start: () => void) => Promise<void>,
  ): Promise<void>
  /** Resolves true for a started or answered command, or once Dispatch confirms the refusal of
   *  a queued one and the file records that fact. A replay can retry the same first reply. */
  settleCommand(key: string, reply: () => Promise<boolean>): Promise<boolean>
  /** The Dispatch message a delivered row is, or undefined for a row of the session's own. */
  messageOf(row: string): string | undefined
  delivered(row: string, messageId: string): Promise<void>
  /** Resolves once every write queued so far has landed. It returns the same promise until a new
   *  write is queued, which a router's `idle` reads to tell that nothing was queued meanwhile
   *  (`routerWrites`, `./user-turn-router`). */
  idle(): Promise<void>
}

export function userTurnState(file: string, restored: UserTurnStateFile): UserTurnState {
  const handled = new Set(restored.handled)
  const commands = new Map(restored.commands.slice(-HANDLED_ATTEMPTS_MAX))
  const refusing = new Map<string, Promise<boolean>>()
  const rows = new Map(restored.rows.map(({ row, message_id }) => [row, message_id]))
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite

  const snapshot = (): string => {
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      commands: [...commands],
      rows: [...rows].slice(-DELIVERED_ROWS_MAX).map(([row, message_id]) => ({ row, message_id })),
    }
    return `${JSON.stringify(state)}\n`
  }

  const afterWrites = (persist: () => void | Promise<void>): Promise<void> => {
    const run = settled.then(persist)
    lastWrite = run
    settled = run.catch(() => undefined)
    return run
  }
  const write = (): Promise<void> => afterWrites(() => writeAtomicStateFile(file, snapshot()))

  return {
    handled: (key) => handled.has(key),
    handle(key) {
      rememberBounded(handled, key, HANDLED_ATTEMPTS_MAX)
      return write()
    },
    command: (key) => commands.get(key),
    queueCommand(key) {
      rememberBoundedEntry(commands, key, "queued", HANDLED_ATTEMPTS_MAX)
      return write()
    },
    startCommand(key, checkRecipient, handoff, guardStart) {
      return afterWrites(() =>
        guardStart(() => {
          checkRecipient()
          rememberBoundedEntry(commands, key, "started", HANDLED_ATTEMPTS_MAX)
          try {
            // Do not yield between recording the start and handing the command to the host.
            writeAtomically(file, snapshot())
          } catch (error) {
            commands.set(key, "queued")
            throw error
          }
          handoff()
        }),
      )
    },
    settleCommand(key, reply) {
      const pending = refusing.get(key)
      if (pending !== undefined) return pending
      const refusal = (async () => {
        const status = commands.get(key)
        if (status === "started" || status === "answered") return true
        rememberBoundedEntry(commands, key, "queued", HANDLED_ATTEMPTS_MAX)
        // The previous queue write may have failed after recording the receipt in memory.
        await write()
        if (!(await reply())) return false
        rememberBoundedEntry(commands, key, "answered", HANDLED_ATTEMPTS_MAX)
        try {
          await write()
        } catch (error) {
          if (commands.has(key)) commands.set(key, "queued")
          throw error
        }
        return true
      })().finally(() => refusing.delete(key))
      refusing.set(key, refusal)
      return refusal
    },
    messageOf: (row) => rows.get(row),
    delivered(row, messageId) {
      // The router records the same pair twice by design - the append event the session reported
      // and the call that delivered it, whichever wins - and the second call has nothing to add.
      // Both callers see the actual write result, including a failure to persist the row.
      if (rows.get(row) === messageId) return lastWrite
      rememberBoundedEntry(rows, row, messageId, DELIVERED_ROWS_MAX)
      return write()
    },
    idle: () => settled,
  }
}

/** Whether one of `entries`, or anything under one that is a directory, shows activity inside
 *  STATE_FILE_MAX_AGE_MS, or cannot be read: nothing read after either can change that, so the
 *  rest is not read. An entry that is gone shows nothing. */
async function activeOrUnreadable(entries: string[]): Promise<boolean> {
  for (let index = 0; index < entries.length; index++) {
    const file = entries[index]
    if (file === undefined) continue
    try {
      const info = await lstat(file)
      const touched = Math.max(info.mtimeMs, info.isFile() ? info.atimeMs : 0)
      if (Date.now() - touched <= STATE_FILE_MAX_AGE_MS) return true
      if (info.isDirectory()) {
        for (const name of await readdir(file)) entries.push(join(file, name))
      }
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue
      return true
    }
  }
  return false
}

/** Takes have no age limit of their own: an as-of cut can keep an old message relevant.
 *  Remove them only with an untouched session's turns state. Cached/cut answers count as
 *  activity too, but are never removed here: a later token can impose that old cut afresh.
 *  After full cleanup an old targeted item has no local take and is excluded again, except a
 *  queued Codex take: its record lives in the Codex inbox's `sent/`, which this sweep keeps, so
 *  the take is recorded again when a resumed session's follower reads its rollout. */
export async function pruneStaleSessionTurns(stateDirectory: string): Promise<void> {
  const directory = join(stateDirectory, TURNS_DIRECTORY)
  const names = await readdir(directory).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  const sessions = new Map<string, string[]>()
  for (const name of names) {
    const suffix = SESSION_ENTRY_SUFFIXES.find((ending) => name.endsWith(ending))
    if (suffix === undefined) {
      const file = join(directory, name)
      if (await writtenLongAgo(file)) await rm(file, { recursive: true, force: true })
      continue
    }
    const encoded = name.slice(0, -suffix.length)
    const files = sessions.get(encoded) ?? []
    files.push(join(directory, name))
    sessions.set(encoded, files)
  }
  for (const [encoded, files] of sessions) {
    const sessionId = decodeURIComponent(encoded)
    // The session's own entries first; its Dispatch state directory is listed only when none of
    // them keeps the session.
    if (
      await activeOrUnreadable([
        ...files,
        replayStateFile(stateDirectory, sessionId),
        roleStateFile(stateDirectory, sessionId),
        sessionTitleFile(stateDirectory, sessionId),
      ])
    ) {
      continue
    }
    let dispatchEntries: string[]
    try {
      const dispatchState = sessionDirectory(process.env, sessionId)
      dispatchEntries = (
        await readdir(dispatchState).catch((error: unknown) => {
          if (hasErrnoCode(error, "ENOENT")) return []
          throw error
        })
      ).map((name) => join(dispatchState, name))
    } catch {
      // Cannot establish the session's last activity: keep its take evidence.
      continue
    }
    if (await activeOrUnreadable(dispatchEntries)) continue
    for (const file of files) await rm(file, { recursive: true, force: true })
  }
}

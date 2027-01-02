import { lstat, readdir, rm } from "node:fs/promises"
import { join } from "node:path"
import { lazySchema } from "@legion/contracts/lazy-schema"
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import type { AcceptedUserTurn } from "@legion/pi-shared/dispatch-user-turn"
import { PROMISED_SUFFIX } from "@legion/pi-shared/write-receipts"
import { z } from "zod"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { readKeptFile, readKeptRows } from "./kept-file"
import { replayStateFile } from "./replay-state"
import { roleStateFile } from "./session-identity"
import {
  STATE_FILE_MAX_AGE_MS,
  sessionTitleFile,
  writeAtomicStateFile,
  writtenLongAgo,
} from "./session-state"
import { QUEUED_SUFFIX, TAKEN_SUFFIX } from "./taken-messages"

const TURNS_DIRECTORY = "turns"
const TURNS_FILE_SUFFIX = ".json"
const SESSION_ENTRY_SUFFIXES = [
  TURNS_FILE_SUFFIX,
  TAKEN_SUFFIX,
  QUEUED_SUFFIX,
  PROMISED_SUFFIX,
] as const

const HANDLED_ATTEMPTS_MAX = 1_000

const DELIVERED_ROWS_MAX = 1_000

const DeliveredRowSchema = z.object({
  row: z.string(),
  message_id: z.string(),
  tagged: z.literal(true).optional(),
})
const CommandReceiptSchema = z.enum(["queued", "started", "answered"])
type CommandReceipt = z.infer<typeof CommandReceiptSchema>

const AttemptKeySchema = /* @__PURE__ */ lazySchema("AttemptKeySchema", () =>
  z.string().regex(/^.+#[1-9][0-9]{0,14}$/),
)

export function splitAttemptKey(key: string): { readonly id: string; readonly attempt: number } {
  const end = key.lastIndexOf("#")
  return { id: key.slice(0, end), attempt: Number(key.slice(end + 1)) }
}

const WaitingPostSchema = z.object({
  attempt: AttemptKeySchema,
  message_id: z.string(),
  body: z.string(),
  mode: z.enum(["aside", "steer"]),
})

export type DeliveredRow = z.infer<typeof DeliveredRowSchema>
export type WaitingPost = z.infer<typeof WaitingPostSchema>

const userTurnStateSchema = (file: string) => {
  const rowsOf = <Row extends z.ZodType>(row: Row) =>
    z.array(z.unknown()).transform((rows) => readKeptRows(file, rows, (each) => row.parse(each)))
  return z.object({
    handled: rowsOf(AttemptKeySchema).default([]),
    commands: rowsOf(z.tuple([AttemptKeySchema, CommandReceiptSchema])).default([]),
    rows: rowsOf(DeliveredRowSchema).default([]),
    host_records: rowsOf(AttemptKeySchema).optional(),
    waiting: rowsOf(WaitingPostSchema).optional(),
  })
}

export type UserTurnStateFile = z.infer<ReturnType<typeof userTurnStateSchema>>

export function userTurnStateFile(stateDirectory: string, sessionId: string): string {
  return join(
    stateDirectory,
    TURNS_DIRECTORY,
    `${encodeURIComponent(sessionId)}${TURNS_FILE_SUFFIX}`,
  )
}

export function firstAttempts(
  handled: readonly string[],
  others: Iterable<string> = [],
): ReadonlyMap<string, number> {
  const first = new Map<string, number>()
  for (const key of [...handled, ...others]) {
    const { id, attempt } = splitAttemptKey(key)
    if (!first.has(id)) first.set(id, attempt)
  }
  if (handled.length < HANDLED_ATTEMPTS_MAX) return first
  return new Map([...first].filter(([, attempt]) => attempt === 1))
}

const readKeptTurns = (file: string): Promise<UserTurnStateFile | undefined> =>
  readKeptFile(file, (state) => userTurnStateSchema(file).parse(state))

export async function readUserTurnState(file: string): Promise<UserTurnStateFile> {
  return (await readKeptTurns(file)) ?? { handled: [], commands: [], rows: [] }
}

export async function markCommandStarted(file: string, key: string): Promise<void> {
  const { host_records: own = [], ...state } = await readUserTurnState(file)
  const commands = new Map(state.commands)
  rememberBoundedEntry(commands, key, "started", HANDLED_ATTEMPTS_MAX)
  const marked: UserTurnStateFile = {
    ...state,
    commands: [...commands],
    host_records: [...own, key].filter((mark) => commands.has(mark)),
  }
  await writeAtomicStateFile(file, `${JSON.stringify(marked)}\n`)
}

export async function readOlderUserTurnState(file: string): Promise<UserTurnStateFile | undefined> {
  const kept = await readKeptTurns(file)
  if (kept === undefined) return undefined
  const { host_records: own, ...state } = kept
  if (own === undefined) return state
  const commands = state.commands.filter(([key]) => !own.includes(key))
  const isEmpty = state.handled.length + commands.length + state.rows.length === 0
  return isEmpty ? undefined : { ...state, commands }
}

export interface UserTurnState {
  handled(key: string): boolean
  handle(key: string): Promise<void>
  command(key: string): CommandReceipt | undefined
  queueCommand(key: string): Promise<void>
  startCommand(
    key: string,
    checkRecipient: () => void,
    handoff: () => void,
    guardStart: (start: () => void) => Promise<void>,
  ): Promise<void>
  settleCommand(key: string, reply: () => Promise<boolean>): Promise<boolean>
  waiting(key: string): AcceptedUserTurn | undefined
  wait(key: string, turn: AcceptedUserTurn): Promise<void>
  endWait(messageId: string): Promise<void>
  messageOf(row: string): string | undefined
  rowsOf(messageId: string): string[]
  taggedRowsOf(messageId: string): string[]
  delivered(row: string, messageId: string, tagged?: boolean): Promise<void>
  refusalsSettled(): Promise<void>
  idle(): Promise<void>
}

export function userTurnState(file: string, restored: UserTurnStateFile): UserTurnState {
  const handled = new Set(restored.handled)
  const commands = new Map(restored.commands.slice(-HANDLED_ATTEMPTS_MAX))
  const refusing = new Map<string, Promise<boolean>>()
  const rows = new Map(restored.rows.map(({ row, ...of }) => [row, of]))
  const rowsWhere = (test: (of: Omit<DeliveredRow, "row">) => boolean): string[] =>
    [...rows].flatMap(([row, of]) => (test(of) ? [row] : []))
  const waiting = new Map(
    (restored.waiting ?? []).map(({ attempt, message_id: messageId, body, mode }) => [
      attempt,
      { messageId, body, mode },
    ]),
  )
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite

  const snapshot = (): string => {
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      commands: [...commands],
      rows: [...rows].slice(-DELIVERED_ROWS_MAX).map(([row, of]) => ({ row, ...of })),
      ...(waiting.size > 0 && {
        waiting: [...waiting].map(([attempt, { messageId, body, mode }]) => ({
          attempt,
          message_id: messageId,
          body,
          mode,
        })),
      }),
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
  const dropWaiting = (messageId: string): boolean => {
    for (const [key, turn] of waiting) {
      if (turn.messageId === messageId) return waiting.delete(key)
    }
    return false
  }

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
    waiting: (key) => waiting.get(key),
    wait(key, turn) {
      rememberBoundedEntry(waiting, key, turn, HANDLED_ATTEMPTS_MAX)
      return write()
    },
    endWait: (messageId) => (dropWaiting(messageId) ? write() : Promise.resolve()),
    messageOf: (row) => rows.get(row)?.message_id,
    rowsOf: (messageId) => rowsWhere((of) => of.message_id === messageId),
    taggedRowsOf: (messageId) =>
      rowsWhere((of) => of.message_id === messageId && of.tagged === true),
    delivered(row, messageId, tagged = false) {
      const known = rows.get(row)
      if (known?.message_id === messageId && (known.tagged === true || !tagged)) return lastWrite
      const of = { message_id: messageId, ...(tagged && { tagged: true as const }) }
      rememberBoundedEntry(rows, row, of, DELIVERED_ROWS_MAX)
      return write()
    },
    async refusalsSettled() {
      while (refusing.size > 0) await Promise.allSettled(refusing.values())
    },
    idle: () => settled,
  }
}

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
      continue
    }
    if (await activeOrUnreadable(dispatchEntries)) continue
    for (const file of files) await rm(file, { recursive: true, force: true })
  }
}

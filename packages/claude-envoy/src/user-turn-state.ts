import { lstat, readdir, rm } from "node:fs/promises"
import { join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts"
import { DELIVERY_DEDUPE_KEY_LIMIT } from "@legion/envoy-client/delivery"
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import type { AcceptedUserTurn } from "@legion/pi-shared/dispatch-user-turn"
import { z } from "zod"
import { rememberBoundedEntry } from "./bounded-set"
import { readKeptFile } from "./kept-file"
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
const SESSION_ENTRY_SUFFIXES = [TURNS_FILE_SUFFIX, TAKEN_SUFFIX, QUEUED_SUFFIX] as const

const HANDLED_ATTEMPTS_MAX = 1_000

const HANDLED_ATTEMPTS_BACKSTOP = DELIVERY_DEDUPE_KEY_LIMIT

const WAITING_TURNS_MAX = 1_000

const DELIVERED_ROWS_MAX = 1_000

const DeliveredRowSchema = z.object({ row: z.string(), message_id: z.string() })
const CommandReceiptSchema = z.enum(["queued", "started", "answered"])
type FinishedCommand = Exclude<CommandReceipt, "queued">
type CommandReceipt = z.infer<typeof CommandReceiptSchema>

const WaitingPostSchema = z.object({
  attempt: z.string(),
  message_id: z.string(),
  body: z.string(),
  mode: z.enum(["aside", "steer"]),
})

export type DeliveredRow = z.infer<typeof DeliveredRowSchema>
export type WaitingPost = z.infer<typeof WaitingPostSchema>

const AttemptKeySchema = z.string().regex(/^.+#[1-9][0-9]{0,14}$/)

export const UserTurnStateSchema = z.object({
  handled: z.array(AttemptKeySchema).default([]),
  commands: z.array(z.tuple([AttemptKeySchema, CommandReceiptSchema])).default([]),
  commands_at: z.record(z.string(), z.number()).optional(),
  handled_at: z.record(z.string(), z.number()).optional(),
  rows: z.array(DeliveredRowSchema).default([]),
  host_records: z.array(z.string()).optional(),
  waiting: z.array(WaitingPostSchema).optional(),
})

export type UserTurnStateFile = z.infer<typeof UserTurnStateSchema>

export function userTurnStateFile(stateDirectory: string, sessionId: string): string {
  return join(
    stateDirectory,
    TURNS_DIRECTORY,
    `${encodeURIComponent(sessionId)}${TURNS_FILE_SUFFIX}`,
  )
}

export function firstAttempts(
  state: Pick<UserTurnStateFile, "handled" | "handled_at" | "commands_at">,
  others: Iterable<string> = [],
  takenAt: ReadonlyMap<string, number> = new Map(),
): ReadonlyMap<string, number> {
  const first = new Map<string, { readonly attempt: number; readonly key: string }>()
  for (const key of [...state.handled, ...others]) {
    const end = key.lastIndexOf("#")
    const id = key.slice(0, end)
    if (!first.has(id)) first.set(id, { attempt: Number(key.slice(end + 1)), key })
  }
  const forgetsByAge = state.handled_at !== undefined || state.commands_at !== undefined
  const handledAt = (key: string): number | undefined => {
    for (const stamps of [state.handled_at, state.commands_at])
      if (stamps !== undefined && Object.hasOwn(stamps, key)) return stamps[key]
    return undefined
  }
  const isFirst = (id: string, { attempt, key }: { attempt: number; key: string }): boolean => {
    if (attempt === 1) return true
    if (!forgetsByAge) return state.handled.length < HANDLED_ATTEMPTS_MAX
    const at = handledAt(key)
    const taken = takenAt.get(id)
    return at !== undefined && taken !== undefined && at <= taken
  }
  return new Map(
    [...first].flatMap(([id, found]) => (isFirst(id, found) ? [[id, found.attempt] as const] : [])),
  )
}

const readKeptTurns = (file: string): Promise<UserTurnStateFile | undefined> =>
  readKeptFile(file, (state) => UserTurnStateSchema.parse(state))

export async function readUserTurnState(file: string): Promise<UserTurnStateFile> {
  return (await readKeptTurns(file)) ?? { handled: [], commands: [], rows: [] }
}

export async function markCommandStarted(file: string, key: string): Promise<void> {
  const restored = await readUserTurnState(file)
  const { host_records: own = [], commands_at: _stamps, ...state } = restored
  const receipts = commandReceipts(restored)
  receipts.remember(key, "started")
  const kept = receipts.snapshot(performance.now(), Date.now())
  const listed = new Set(kept.commands.map(([command]) => command))
  const marked: UserTurnStateFile = {
    ...state,
    ...kept,
    host_records: [...own, key].filter((mark) => listed.has(mark)),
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
  delivered(row: string, messageId: string): Promise<void>
  refusalsSettled(): Promise<void>
  idle(): Promise<void>
}

function receiptWindow<Value>(
  restored: Iterable<readonly [string, Value]>,
  restoreAge: (key: string) => number,
) {
  const restoredAt = performance.now()
  const entries = new Map(
    Array.from(
      restored,
      ([key, value]) => [key, { value, at: restoredAt - restoreAge(key) }] as const,
    )
      .filter(([, { at }]) => restoredAt - at < DELIVERY_DUPLICATE_WINDOW_MS)
      .sort(([, a], [, b]) => a.at - b.at)
      .slice(-HANDLED_ATTEMPTS_BACKSTOP),
  )
  const forget = (): void => {
    const passed = performance.now() - DELIVERY_DUPLICATE_WINDOW_MS
    for (const [key, { at }] of entries) {
      if (at > passed) break
      entries.delete(key)
    }
  }
  return {
    get(key: string): Value | undefined {
      forget()
      return entries.get(key)?.value
    },
    set(key: string, value: Value): void {
      entries.delete(key)
      rememberBoundedEntry(
        entries,
        key,
        { value, at: performance.now() },
        HANDLED_ATTEMPTS_BACKSTOP,
      )
    },
    delete(key: string): void {
      entries.delete(key)
    },
    snapshot(
      now: number,
      wall: number,
    ): { values: [string, Value][]; timestamps: Record<string, number> } {
      forget()
      return {
        values: Array.from(entries, ([key, { value }]) => [key, value]),
        timestamps: Object.fromEntries(
          Array.from(entries, ([key, { at }]) => [key, Math.ceil(wall - (now - at))]),
        ),
      }
    },
  }
}

function stampAge(restoredAt: number, key: string, stamps?: Record<string, number>): number {
  const at = stamps !== undefined && Object.hasOwn(stamps, key) ? stamps[key] : undefined
  return Math.max(0, restoredAt - (at ?? restoredAt))
}

function commandReceipts(
  restored: Pick<UserTurnStateFile, "commands" | "commands_at" | "handled_at">,
) {
  const restoredAt = Date.now()
  const stamps = restored.commands_at ?? restored.handled_at
  const queued = new Set<string>()
  const restoredCommands = new Map<string, FinishedCommand>()
  for (const [key, receipt] of restored.commands) {
    if (receipt === "queued") {
      restoredCommands.delete(key)
      queued.add(key)
    } else {
      queued.delete(key)
      restoredCommands.set(key, receipt)
    }
  }
  const finished = receiptWindow(restoredCommands, (key) => stampAge(restoredAt, key, stamps))
  return {
    command: (key: string): CommandReceipt | undefined =>
      queued.has(key) ? "queued" : finished.get(key),
    remember(key: string, receipt: CommandReceipt): void {
      if (receipt === "queued") {
        finished.delete(key)
        queued.add(key)
      } else {
        queued.delete(key)
        finished.set(key, receipt)
      }
    },
    snapshot(now: number, wall: number): Pick<UserTurnStateFile, "commands" | "commands_at"> {
      const done = finished.snapshot(now, wall)
      return {
        commands: [
          ...Array.from(queued, (key): [string, "queued"] => [key, "queued"]),
          ...done.values,
        ],
        ...(done.values.length > 0 && { commands_at: done.timestamps }),
      }
    },
  }
}

export function userTurnState(file: string, restored: UserTurnStateFile): UserTurnState {
  const restoredAt = Date.now()
  const handled = receiptWindow(
    Array.from(new Set(restored.handled), (key) => [key, true] as const),
    (key) => stampAge(restoredAt, key, restored.handled_at),
  )
  const receipts = commandReceipts(restored)
  const refusing = new Map<string, Promise<boolean>>()
  const rows = new Map(restored.rows.map(({ row, message_id }) => [row, message_id]))
  const waiting = new Map(
    (restored.waiting ?? []).map(({ attempt, message_id: messageId, body, mode }) => [
      attempt,
      { messageId, body, mode },
    ]),
  )
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite

  const command = receipts.command
  const rememberCommand = receipts.remember

  const snapshot = (): string => {
    const now = performance.now()
    const wall = Date.now()
    const attempts = handled.snapshot(now, wall)
    const state: UserTurnStateFile = {
      handled: attempts.values.map(([key]) => key),
      ...receipts.snapshot(now, wall),
      ...(attempts.values.length > 0 && { handled_at: attempts.timestamps }),
      rows: [...rows].slice(-DELIVERED_ROWS_MAX).map(([row, message_id]) => ({ row, message_id })),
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
    handled: (key) => handled.get(key) === true,
    handle(key) {
      if (handled.get(key) === undefined) handled.set(key, true)
      return write()
    },
    command,
    queueCommand(key) {
      rememberCommand(key, "queued")
      return write()
    },
    startCommand(key, checkRecipient, handoff, guardStart) {
      return afterWrites(() =>
        guardStart(() => {
          checkRecipient()
          rememberCommand(key, "started")
          try {
            writeAtomically(file, snapshot())
          } catch (error) {
            rememberCommand(key, "queued")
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
        const status = command(key)
        if (status === "started" || status === "answered") return true
        rememberCommand(key, "queued")
        await write()
        if (!(await reply())) return false
        rememberCommand(key, "answered")
        try {
          await write()
        } catch (error) {
          rememberCommand(key, "queued")
          throw error
        }
        return true
      })().finally(() => refusing.delete(key))
      refusing.set(key, refusal)
      return refusal
    },
    waiting: (key) => waiting.get(key),
    wait(key, turn) {
      rememberBoundedEntry(waiting, key, turn, WAITING_TURNS_MAX)
      return write()
    },
    endWait: (messageId) => (dropWaiting(messageId) ? write() : Promise.resolve()),
    messageOf: (row) => rows.get(row),
    rowsOf: (messageId) => [...rows].flatMap(([row, id]) => (id === messageId ? [row] : [])),
    delivered(row, messageId) {
      if (rows.get(row) === messageId) return lastWrite
      rememberBoundedEntry(rows, row, messageId, DELIVERED_ROWS_MAX)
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

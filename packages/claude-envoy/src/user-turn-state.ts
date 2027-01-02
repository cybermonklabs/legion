import { lstat, readdir, rm } from "node:fs/promises"
import { join } from "node:path"
import { lazySchema } from "@legion/contracts/lazy-schema"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { z } from "zod"
import { readKeptFile, readKeptRows } from "./kept-file"
import { replayStateFile } from "./replay-state"
import { roleStateFile } from "./session-identity"
import { STATE_FILE_MAX_AGE_MS, sessionTitleFile, writtenLongAgo } from "./session-state"
import { QUEUED_SUFFIX, TAKEN_SUFFIX } from "./taken-messages"

const TURNS_DIRECTORY = "turns"
const TURNS_FILE_SUFFIX = ".json"
const SESSION_ENTRY_SUFFIXES = [TURNS_FILE_SUFFIX, TAKEN_SUFFIX, QUEUED_SUFFIX] as const

const HANDLED_ATTEMPTS_MAX = 1_000

const DeliveredRowSchema = z.object({ row: z.string(), message_id: z.string() })
const CommandReceiptSchema = z.enum(["queued", "started", "answered"])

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

export async function readOlderUserTurnState(file: string): Promise<UserTurnStateFile | undefined> {
  const kept = await readKeptTurns(file)
  if (kept === undefined) return undefined
  const { host_records: own, ...state } = kept
  if (own === undefined) return state
  const commands = state.commands.filter(([key]) => !own.includes(key))
  const isEmpty = state.handled.length + commands.length + state.rows.length === 0
  return isEmpty ? undefined : { ...state, commands }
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

import { existsSync, readFileSync } from "node:fs"
import { readdir, readFile, rm, stat } from "node:fs/promises"
import { uptime } from "node:os"
import { basename, dirname, join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { pruneStateDirectory, writeAtomicStateFile, writtenLongAgo } from "./session-state"

const PersistedRole = z.object({
  session_id: z.string().min(1),
  role: z.string().min(1),
  client_instance_id: z.string().min(1).optional(),
})

export type RoleRecord = z.infer<typeof PersistedRole>

const LeftRoleEntry = z.object({
  role: z.string().min(1),
  session_id: z.string().min(1),
  left_by: z.string().min(1).optional(),
  until: z.number().optional(),
})

export type LeftRole = z.infer<typeof LeftRoleEntry>

const LeftRoles = z.array(LeftRoleEntry)

const RequestedRole = PersistedRole.extend({ leaves: LeftRoleEntry.optional() })

export type AskedRole = z.infer<typeof RequestedRole>

export class SessionIdentity {
  #id: string

  constructor(
    id: string,
    readonly directory: string,
  ) {
    this.#id = id
  }

  get id(): string {
    return this.#id
  }

  set(next: string): void {
    this.#id = next
  }
}

export function sessionHandoffDirectory(stateDirectory: string, claudePid: number): string {
  return join(stateDirectory, "sessions", String(claudePid))
}

export function sessionHandoffFile(stateDirectory: string, claudePid: number): string {
  return join(sessionHandoffDirectory(stateDirectory, claudePid), "session-id")
}

const forkedFromFile = (handoffFile: string): string => join(dirname(handoffFile), "forked-from")

const ROLES_DIRECTORY = "roles"

const LEFT_SESSION_SUFFIX = ".left"

export function leftSessionFile(stateDirectory: string, sessionId: string): string {
  const name = `${encodeURIComponent(sessionId)}${LEFT_SESSION_SUFFIX}`
  return join(stateDirectory, ROLES_DIRECTORY, name)
}

export function roleStateFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, ROLES_DIRECTORY, `${encodeURIComponent(sessionId)}.json`)
}

export function askedRoleFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, ROLES_DIRECTORY, `${encodeURIComponent(sessionId)}.asked.json`)
}

export function leftRolesFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, ROLES_DIRECTORY, `${encodeURIComponent(sessionId)}.left.json`)
}

export class UnparseableRoleRecordError extends Error {
  readonly name = "UnparseableRoleRecordError"

  constructor(roleFile: string, cause: unknown) {
    super(`the role record ${roleFile} cannot be parsed (${messageFor(cause)})`, { cause })
  }
}

async function readRoleState<Schema extends z.ZodType>(
  roleFile: string,
  schema: Schema,
): Promise<z.infer<Schema> | undefined> {
  let bytes: string
  try {
    bytes = await readFile(roleFile, "utf8")
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
  try {
    return schema.parse(JSON.parse(bytes))
  } catch (error) {
    throw new UnparseableRoleRecordError(roleFile, error)
  }
}

export function readPersistedRole(roleFile: string): Promise<RoleRecord | undefined> {
  return readRoleState(roleFile, PersistedRole)
}

export function readAskedRole(askedFile: string): Promise<AskedRole | undefined> {
  return readRoleState(askedFile, RequestedRole)
}

export async function writePersistedRole(roleFile: string, state: AskedRole): Promise<void> {
  await writeAtomicStateFile(roleFile, `${JSON.stringify(state)}\n`)
}

export async function readLeftRoles(leftFile: string): Promise<readonly LeftRole[]> {
  return (await readRoleState(leftFile, LeftRoles)) ?? []
}

export async function writeLeftRoles(leftFile: string, left: readonly LeftRole[]): Promise<void> {
  if (left.length === 0) await rm(leftFile, { force: true })
  else await writeAtomicStateFile(leftFile, `${JSON.stringify(left)}\n`)
}

export async function writeSessionHandoff(
  file: string,
  sessionId: string,
  isFork = false,
): Promise<void> {
  const next = sessionId.trim()
  const source = await readSessionHandoff(file)
  if (source !== next) {
    if (isFork && source !== undefined) {
      const lines = [next, source, ...(await readForkedFrom(file, source))]
      await writeAtomicStateFile(forkedFromFile(file), `${lines.join("\n")}\n`)
    } else await rm(forkedFromFile(file), { force: true })
  }
  await writeAtomicStateFile(file, `${next}\n`)
}

export async function readForkedFrom(file: string, sessionId: string): Promise<readonly string[]> {
  try {
    const [fork, ...sources] = (await readFile(forkedFromFile(file), "utf8")).trim().split("\n")
    return fork === sessionId ? sources : []
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  }
}

export async function readSessionHandoff(file: string): Promise<string | undefined> {
  try {
    const id = (await readFile(file, "utf8")).trim()
    return id.length === 0 ? undefined : id
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
}

export function readLeftSession(
  stateDirectory: string,
  sessionId: string,
): Promise<string | undefined> {
  return readSessionHandoff(leftSessionFile(stateDirectory, sessionId))
}

export async function readLeftSessions(
  stateDirectory: string,
  sessionId: string,
): Promise<readonly string[]> {
  const sessions = [sessionId]
  for (;;) {
    const left = await readLeftSession(stateDirectory, sessions.at(-1) ?? sessionId)
    if (left === undefined || sessions.includes(left)) return sessions.slice(1)
    sessions.push(left)
  }
}

/** @internal Removes each note that names this session as the one before, since the person is back in it. */
export async function forgetNotesOf(stateDirectory: string, sessionId: string): Promise<void> {
  const directory = join(stateDirectory, ROLES_DIRECTORY)
  const names = await readdir(directory).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  for (const name of names) {
    if (!name.endsWith(LEFT_SESSION_SUFFIX)) continue
    const note = join(directory, name)
    if ((await readSessionHandoff(note)) === sessionId) await rm(note, { force: true })
  }
}

const TICKS_PER_SECOND = 100
const CLOCK_SLACK_MS = 2_000

export type ServedBefore =
  | { readonly kind: "nothing" }
  | { readonly kind: "unknown" }
  | { readonly kind: "session"; readonly id: string }

async function servedBefore(file: string, claudePid: number): Promise<ServedBefore> {
  let written: number
  let id: string | undefined
  try {
    written = (await stat(file)).mtimeMs
    id = await readSessionHandoff(file)
  } catch (error) {
    return { kind: hasErrnoCode(error, "ENOENT") ? "nothing" : "unknown" }
  }
  const ticks = procStarted(claudePid)
  if (ticks === undefined || id === undefined) return { kind: "unknown" }
  const started = Date.now() - uptime() * 1_000 + (Number(ticks) / TICKS_PER_SECOND) * 1_000
  return written + CLOCK_SLACK_MS < started ? { kind: "nothing" } : { id, kind: "session" }
}

export async function noteLeftSession(
  stateDirectory: string,
  sessionId: string,
  left: string,
): Promise<void> {
  await writeAtomicStateFile(leftSessionFile(stateDirectory, sessionId), `${left}\n`)
}

export async function noteClearedSession(
  stateDirectory: string,
  handoffFile: string,
  sessionId: string,
): Promise<void> {
  const left = await readSessionHandoff(handoffFile)
  if (left !== undefined && left !== sessionId) {
    await noteLeftSession(stateDirectory, sessionId, left)
  }
}

export async function takeSessionHandoff(
  file: string,
  claudePid: number,
  sessionId: string,
  isFork = false,
): Promise<ServedBefore> {
  const before = await servedBefore(file, claudePid)
  try {
    await writeSessionHandoff(file, sessionId, isFork)
  } catch (error) {
    await rm(file, { force: true })
    throw error
  }
  return before
}

export function processExists(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return true
  } catch (error) {
    return hasErrnoCode(error, "EPERM")
  }
}

export const processReads = {
  hasProc: existsSync("/proc/self/stat"),
  proc: "/proc",
}

export function procStat(pid: number): readonly string[] | undefined {
  try {
    const stat = readFileSync(`${processReads.proc}/${pid}/stat`, "utf8")
    return stat.slice(stat.lastIndexOf(")") + 2).split(" ")
  } catch {
    return undefined
  }
}

export function procStarted(pid: number): string | undefined {
  return procStat(pid)?.[19]
}

export async function pruneStaleSessionHandoffs(stateDirectory: string): Promise<void> {
  await pruneStateDirectory(join(stateDirectory, "sessions"), (file) => {
    const pid = basename(file)
    return /^\d+$/.test(pid) && !processExists(Number(pid))
  })
}

export async function pruneStaleSessionRoles(
  stateDirectory: string,
  currentSessionId: string,
): Promise<void> {
  const own = roleStateFile(stateDirectory, currentSessionId)
  await pruneStateDirectory(
    join(stateDirectory, ROLES_DIRECTORY),
    async (file) => file !== own && (await writtenLongAgo(file)),
  )
}

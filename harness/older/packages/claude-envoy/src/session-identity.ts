import { existsSync, readFileSync } from "node:fs"
import { readFile, rm, stat } from "node:fs/promises"
import { uptime } from "node:os"
import { basename, join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { pruneStateDirectory, writeAtomicStateFile, writtenLongAgo } from "./session-state"

const PersistedRole = z.object({
  session_id: z.string().min(1),
  role: z.string().min(1),
  client_instance_id: z.string().min(1).optional(),
})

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

const ROLES_DIRECTORY = "roles"

export function roleStateFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, ROLES_DIRECTORY, `${encodeURIComponent(sessionId)}.json`)
}

export class UnparseableRoleRecordError extends Error {
  readonly name = "UnparseableRoleRecordError"

  constructor(roleFile: string, cause: unknown) {
    super(`the role record ${roleFile} cannot be parsed (${messageFor(cause)})`, { cause })
  }
}

export async function readPersistedRole(
  roleFile: string,
): Promise<z.infer<typeof PersistedRole> | undefined> {
  let bytes: string
  try {
    bytes = await readFile(roleFile, "utf8")
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
  try {
    return PersistedRole.parse(JSON.parse(bytes))
  } catch (error) {
    throw new UnparseableRoleRecordError(roleFile, error)
  }
}

export async function writePersistedRole(
  roleFile: string,
  state: z.infer<typeof PersistedRole>,
): Promise<void> {
  await writeAtomicStateFile(roleFile, `${JSON.stringify(state)}\n`)
}

export async function writeSessionHandoff(file: string, sessionId: string): Promise<void> {
  await writeAtomicStateFile(file, `${sessionId.trim()}\n`)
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

export async function takeSessionHandoff(
  file: string,
  claudePid: number,
  sessionId: string,
): Promise<ServedBefore> {
  const before = await servedBefore(file, claudePid)
  try {
    await writeSessionHandoff(file, sessionId)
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

export function procStarted(pid: number): string | undefined {
  try {
    const stat = readFileSync(`${processReads.proc}/${pid}/stat`, "utf8")
    return stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19]
  } catch {
    return undefined
  }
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

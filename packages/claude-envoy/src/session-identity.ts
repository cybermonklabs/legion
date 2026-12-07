import { spawnSync } from "node:child_process"
import { existsSync, readFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { basename, join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { pruneStateDirectory, writeAtomicStateFile, writtenLongAgo } from "./session-state"

/**
 * The role record on disk: the session the role was claimed for, the role, and the process that
 * wrote the record.
 *
 * `client_instance_id` is the writer's client instance — one Claude Code channel-server process,
 * the same id its registrations and its claims carry. One state directory is read by two
 * processes whenever a second `claude` resumes a live session's id, and the record is keyed by
 * session id alone, so without the writer a process cannot tell its own record from the other's.
 * It is optional because a record written before the field existed carries none: such a record
 * loads and is read as written by no known process (`restoreRole` in the channel server presses
 * it as it always did).
 */
const PersistedRole = z.object({
  session_id: z.string().min(1),
  role: z.string().min(1),
  client_instance_id: z.string().min(1).optional(),
})

/**
 * The session id the channel server acts as, held once and passed by reference.
 *
 * Claude Code mints a new session id on `/clear` but a stdio MCP server keeps the
 * `CLAUDE_CODE_SESSION_ID` it was spawned with, so the server learns the current id
 * from the SessionStart hook's handoff file and rebinds. Every registration, tool
 * call, role claim, and deregistration reads `id` at the moment it runs.
 */
export class SessionIdentity {
  #id: string

  constructor(
    id: string,
    /** The Claude project directory Dispatch operations are scoped to. */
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

/**
 * Per-Claude-process handoff: `${CLAUDE_PLUGIN_DATA}/sessions/<pid>/session-id`, where
 * `<pid>` is the `claude` process both the SessionStart hook and the stdio MCP server are
 * spawned by. Two concurrent Claude sessions therefore never share a file.
 */
export function sessionHandoffDirectory(stateDirectory: string, claudePid: number): string {
  return join(stateDirectory, "sessions", String(claudePid))
}

export function sessionHandoffFile(stateDirectory: string, claudePid: number): string {
  return join(sessionHandoffDirectory(stateDirectory, claudePid), "session-id")
}

const ROLES_DIRECTORY = "roles"

/** Role state is keyed by session id so `claude --resume <id>` finds the role it held. The
 *  `.json` suffix keeps the name a path segment: `encodeURIComponent` leaves a dot alone, so a
 *  session id of `.` or `..` would otherwise name the directory itself or its parent. */
export function roleStateFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, ROLES_DIRECTORY, `${encodeURIComponent(sessionId)}.json`)
}

/**
 * A role record whose bytes cannot be parsed — truncated, hand-edited, written by a later format.
 * Thrown only by `readPersistedRole`, the one place that knows the bytes came from the file and
 * not from a listener answering a claim: no later read of the same bytes succeeds, so unlike every
 * other failure to restore a role it is not worth retrying.
 */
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

export function processExists(pid: number): boolean {
  try {
    process.kill(pid, 0)
    return true
  } catch (error) {
    return hasErrnoCode(error, "EPERM")
  }
}

/** How the hooks and the servers run `ps`: in one fixed environment, so the start time each prints
 *  is the same text (macOS's `ps` formats it by the locale and the time zone). */
const PS_ENV = { LC_ALL: "C", PATH: process.env["PATH"] ?? "/usr/bin:/bin", TZ: "UTC" } as const

/** The time a synchronous `ps` gets from a caller that gives it none: the bound every such read
 *  had before the hooks gave `ps` what their own deadline leaves (`processStarted`). */
const PS_TIMEOUT_MS = 1_000

/** What `psLater` needs of a `ps` it started. */
interface PsProcess {
  readonly stdout: ReadableStream<Uint8Array>
  readonly exited: Promise<number>
}

/** Where the plugin reads a process: `proc` (/proc) when `hasProc`, a pid with no entry there being
 *  a process gone; else `ps`, run through `spawn` (without holding the event loop) or `spawnSync`.
 *  A test points these elsewhere to run the no-/proc path on a host that has /proc. */
export const processReads = {
  hasProc: existsSync("/proc/self/stat"),
  proc: "/proc",
  ps: "ps",
  spawn: (argv: string[]): PsProcess =>
    Bun.spawn(argv, { env: PS_ENV, stderr: "ignore", stdout: "pipe" }),
  spawnSync,
}

/** When process `pid` started by `/proc/<pid>/stat` alone: its 22nd field (clock ticks since
 *  boot); undefined where that file cannot be read (no /proc, or no such process). */
export function procStarted(pid: number): string | undefined {
  try {
    const stat = readFileSync(`${processReads.proc}/${pid}/stat`, "utf8")
    return stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19]
  } catch {
    return undefined
  }
}

/** What one `ps` call gave: its output, or why it gave none. */
export type PsOutcome = { readonly stdout: string } | { readonly failure: string }

/** Runs `ps -o <field>= -p <pid>` and waits for it, giving it `psTimeoutMs`. */
export function psNow(field: string, pid: number, psTimeoutMs = PS_TIMEOUT_MS): PsOutcome {
  if (psTimeoutMs <= 0) return { failure: "no time was left to run ps" }
  const ps = processReads.spawnSync(processReads.ps, ["-o", `${field}=`, "-p", String(pid)], {
    encoding: "utf8",
    env: PS_ENV,
    timeout: psTimeoutMs,
  })
  return psOutcome(ps.status, ps.stdout ?? "", ps.error, psTimeoutMs)
}

/** Runs `ps -o <field>= -p <pid>` for a caller with no deadline: without holding the event loop,
 *  given as long as it takes. A `ps` that cannot be started (`ENOENT`, `EAGAIN`, `EMFILE`) is a
 *  failure named, never a rejection. */
export async function psLater(field: string, pid: number): Promise<PsOutcome> {
  try {
    const ps = processReads.spawn([processReads.ps, "-o", `${field}=`, "-p", String(pid)])
    const [stdout, status] = await Promise.all([new Response(ps.stdout).text(), ps.exited])
    return psOutcome(status, stdout, undefined, undefined)
  } catch (error) {
    return {
      failure: `ps could not run: ${error instanceof Error ? error.message : String(error)}`,
    }
  }
}

/** What `ps` gave from its exit, output and error. */
function psOutcome(
  status: number | null,
  stdout: string,
  error: Error | undefined,
  psTimeoutMs: number | undefined,
): PsOutcome {
  if (error !== undefined) {
    const code = (error as NodeJS.ErrnoException).code
    return code === "ETIMEDOUT"
      ? { failure: `ps did not answer within ${psTimeoutMs} ms` }
      : { failure: `ps could not run: ${error.message}` }
  }
  if (status !== 0 || stdout.trim() === "") return { failure: "ps found no such process" }
  return { stdout: stdout.trim() }
}

/** The start `ps` gave, prefixed `ps:`; undefined, telling `why`, where it gave none. */
function psStarted(outcome: PsOutcome, why: (failure: string) => void): string | undefined {
  if ("stdout" in outcome) return `ps:${outcome.stdout}`
  why(outcome.failure)
  return undefined
}

/** When process `pid` started: `procStarted`, or where there is no /proc (macOS), `ps`'s start time
 *  to the second, prefixed `ps:`, which a reused pid does not repeat within a second of the process
 *  it replaced exiting. Where there is /proc, a pid with no entry there is a process gone, and no
 *  `ps` runs for it. `ps` gets `psTimeoutMs`: a hook gives it what its own deadline leaves
 *  (`hookDeadline`), since on a loaded host `ps` can take seconds and a start not read in time is a
 *  session not recorded; a caller that gives none gets `PS_TIMEOUT_MS`. Undefined where neither can
 *  be read in that time, telling `why`. Two processes that had one id never share it. */
export function processStarted(
  pid: number,
  psTimeoutMs = PS_TIMEOUT_MS,
  why: (failure: string) => void = () => {},
): string | undefined {
  const started = procStarted(pid)
  if (started !== undefined) return started
  if (processReads.hasProc) {
    why(`process ${pid} has no ${processReads.proc} entry`)
    return undefined
  }
  return psStarted(psNow("lstart", pid, psTimeoutMs), why)
}

/** When process `pid` started, for a caller with no deadline (a server): as `processStarted`, but
 *  `ps` runs without holding the event loop and is given as long as it takes (`psLater`), so a
 *  slow `ps` costs a wait and never the start; the caller bounds that wait by its own facts. */
export async function processStartedLater(pid: number): Promise<string | undefined> {
  const started = procStarted(pid)
  if (started !== undefined || processReads.hasProc) return started
  return psStarted(await psLater("lstart", pid), () => {})
}

export async function pruneStaleSessionHandoffs(stateDirectory: string): Promise<void> {
  await pruneStateDirectory(join(stateDirectory, "sessions"), (file) => {
    const pid = basename(file)
    return /^\d+$/.test(pid) && !processExists(Number(pid))
  })
}

/**
 * Drop `roles/` records nothing has touched in `STATE_FILE_MAX_AGE_MS`, by the age rule the
 * title records follow, except the record of `currentSessionId` — the session running the sweep.
 *
 * A record's mtime is when its session was last seen holding the role: every heartbeat on which
 * the listener still names the session as holder touches the record, and so does every heartbeat
 * a refused process spends pressing its claim again (`refreshRoleRecord` in the channel server),
 * so this age reaches only a record whose session has not confirmed its role for that long — in
 * practice one that stopped running. Only one path removes a role file by hand — a soft
 * `setRole` refused (`claimed: false`, the listener's 409) naming a session other than the one
 * the record is for, which says that session demonstrably no longer holds the role — never any
 * answer of the publish route, and never a refusal naming the record's own session, which is the
 * role held under that id by another process. So a session that holds its role to the end leaves
 * its file behind, and the handoff sweep cannot reach it: that one walks `sessions/<pid>/` and
 * asks the operating system about a pid, while a role file is keyed by session id and has no
 * process left to ask about.
 *
 * The sweep runs at startup, before any heartbeat has touched anything, and a session whose claim
 * the listener refused there has not touched its own record either: age alone would expire the
 * record of the very session that is running, and the retry queued for its next heartbeat would
 * find nothing left to restore. Expiring an abandoned record is this sweep's whole point, and the
 * running session's own record is by construction not abandoned, so it is the one record age does
 * not decide.
 */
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

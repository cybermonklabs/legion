import { readFileSync, rmSync, statSync, writeFileSync } from "node:fs"
import { dirname, extname, join } from "node:path"
import { fileURLToPath } from "node:url"
import type { OpenAsksResponse } from "@legion/contracts"
import { urlForText } from "@legion/contracts/log-text"
import type { ActiveDispatchConfig } from "@legion/envoy-client/dispatch-config"
import { AnswerCut, DispatchClient } from "@legion/envoy-client/dispatch-http"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import {
  isSessionAnswersSnapshot,
  type SessionAnswersSnapshot,
} from "@legion/envoy-client/session-answers"
import { z } from "zod"

export const READER_LOCK = "answers-refresh.lock"
export const READER_OUTCOME = "answers-refresh.json"
export const READER_POLL_MS = 20
const READER_LOCK_STALE_MS = 30_000

export const DEVICE_LOGIN_READ =
  "the read with this machine's device login, which a process of its own makes,"

const OpenAsksOutcome = z.union([
  z.object({
    snapshot: z.custom<OpenAsksResponse>(
      (value) =>
        typeof value === "object" && value !== null && "asks" in value && Array.isArray(value.asks),
    ),
    as_of: z.string().nullable(),
    started_at: z.number(),
  }),
  z.object({ failure: z.string(), started_at: z.number() }),
])

export const ReaderOutcome = z.object({
  finished_at: z.number(),
  dispatch_url: z.string().nullable(),
  text: z.string().nullable(),
  snapshot: z.custom<SessionAnswersSnapshot>(isSessionAnswersSnapshot).nullable().optional(),
  reason: z.string().nullable().optional(),
  notice: z.string().nullable().optional(),
  open_asks: OpenAsksOutcome.nullable().optional(),
})
export type ReaderOutcome = z.infer<typeof ReaderOutcome>

export function readerLockHeld(lock: string): boolean {
  let age: number
  let text: string
  try {
    age = Date.now() - statSync(lock).mtimeMs
    text = readFileSync(lock, "utf8")
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    throw error
  }
  if (age > READER_LOCK_STALE_MS) return false
  const pid = Number(text)
  if (!Number.isSafeInteger(pid) || pid <= 0) return true
  try {
    process.kill(pid, 0)
    return true
  } catch (error) {
    return !hasErrnoCode(error, "ESRCH")
  }
}

export function takeReaderLock(lock: string): boolean {
  for (let attempt = 0; attempt < 2; attempt++) {
    try {
      writeFileSync(lock, String(process.pid), { flag: "wx", mode: 0o600 })
      return true
    } catch (error) {
      if (!hasErrnoCode(error, "EEXIST")) throw error
    }
    if (readerLockHeld(lock)) return false
    rmSync(lock, { force: true })
  }
  return false
}

function readerOutcome(file: string, since: number): ReaderOutcome | undefined {
  let value: unknown
  try {
    value = JSON.parse(readFileSync(file, "utf8"))
  } catch {
    return undefined
  }
  const outcome = ReaderOutcome.safeParse(value)
  return outcome.success && outcome.data.finished_at >= since ? outcome.data : undefined
}

const START_DETACHED =
  'const reader = Bun.spawn(process.argv.slice(1), { stdin: "ignore", stdout: "ignore", stderr: "ignore", detached: true }); reader.unref(); await Bun.write(Bun.stdout, String(reader.pid))'

export async function startReader(
  entry: string,
  session: string,
  cwd: string,
  host: string,
  leaveTree: boolean,
): Promise<number | undefined> {
  const bunArgs = host === "codex" ? ["--no-env-file", "--config=/dev/null"] : []
  const reader = [
    process.execPath,
    ...bunArgs,
    entry,
    "answers-refresh",
    session,
    cwd,
    "--host",
    host,
  ]
  if (!leaveTree) {
    const child = Bun.spawn(reader, {
      stdin: "ignore",
      stdout: "ignore",
      stderr: "ignore",
      detached: true,
    })
    child.unref()
    return child.pid
  }
  const starter = Bun.spawn([process.execPath, ...bunArgs, "-e", START_DETACHED, "--", ...reader], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "ignore",
  })
  const [named] = await Promise.all([new Response(starter.stdout).text(), starter.exited])
  const pid = Number(named)
  return Number.isSafeInteger(pid) && pid > 0 ? pid : undefined
}

export function readerEntryBeside(moduleUrl: string): string {
  const module = fileURLToPath(moduleUrl)
  return join(dirname(module), `session-hook${extname(module)}`)
}

export function leavesReadToReader(dispatch: ActiveDispatchConfig): boolean {
  return dispatch.broker?.deviceLogin === true
}

export async function awaitReader(options: {
  readonly entry: string
  readonly session: string
  readonly cwd: string
  readonly host: string
  readonly leaveTree: boolean
  readonly dispatchUrl: string
  readonly since: number
  readonly by: number
  readonly what: string
  readonly accepts?: ((outcome: ReaderOutcome) => boolean) | undefined
  readonly pause?: ((now: number) => number) | undefined
  readonly started?: ((pid: number) => void) | undefined
  readonly start?: typeof startReader | undefined
}): Promise<{ readonly outcome: ReaderOutcome } | { readonly reason: string }> {
  const start = options.start ?? startReader
  try {
    const directory = sessionDirectory(process.env, options.session)
    const lock = join(directory, READER_LOCK)
    const file = join(directory, READER_OUTCOME)
    let ownStarted = false
    for (;;) {
      if (!ownStarted && !readerLockHeld(lock)) {
        ownStarted = true
        const pid = await Promise.race([
          start(options.entry, options.session, options.cwd, options.host, options.leaveTree),
          Bun.sleep(Math.max(0, options.by - performance.now())).then(() => null),
        ])
        if (pid === undefined)
          return { reason: "the process that reads in this hook's place did not start" }
        if (pid !== null) options.started?.(pid)
      }
      const outcome = readerOutcome(file, options.since)
      if (outcome !== undefined) {
        if (outcome.dispatch_url !== options.dispatchUrl) {
          const read =
            outcome.dispatch_url === null
              ? "no Dispatch"
              : urlForText(outcome.dispatch_url, "another Dispatch URL")
          return { reason: `the refresher read ${read}, not the Dispatch envoy.json names now` }
        }
        if (options.accepts?.(outcome) ?? true) return { outcome }
      }
      const now = performance.now()
      if (Math.round(options.by - now) <= 0) {
        return {
          reason: `${options.what} had not finished ${Math.round(options.by)} ms after the hook started`,
        }
      }
      await Bun.sleep(options.pause?.(now) ?? Math.min(READER_POLL_MS, options.by - now))
    }
  } catch (error) {
    return { reason: messageFor(error) }
  }
}

export type OpenAsksRead =
  | { readonly snapshot: OpenAsksResponse; readonly asOf: string | undefined }
  | { readonly reason: string }

export async function readOpenAsks(
  dispatch: ActiveDispatchConfig,
  session: string,
  options: { readonly deadlineMs: number; readonly userAgent: string },
): Promise<OpenAsksRead> {
  try {
    const cut = new AnswerCut()
    const snapshot = await new DispatchClient(dispatch.url, dispatch.credential, fetch, {
      deadlineMs: options.deadlineMs,
      userAgent: options.userAgent,
    }).openAsks(session, undefined, cut)
    return { snapshot, asOf: cut.cut }
  } catch (error) {
    return { reason: messageFor(error) }
  }
}

export async function openAsksFromReader(options: {
  readonly entry: string
  readonly session: string
  readonly cwd: string
  readonly host: string
  readonly dispatchUrl: string
  readonly waitMs: number
  readonly start?: typeof startReader | undefined
}): Promise<OpenAsksRead> {
  const since = Date.now()
  const waited = await awaitReader({
    ...options,
    leaveTree: true,
    since,
    by: performance.now() + options.waitMs,
    what: DEVICE_LOGIN_READ,
    accepts: (outcome) =>
      outcome.open_asks === undefined ||
      outcome.open_asks === null ||
      outcome.open_asks.started_at >= since,
  })
  if ("reason" in waited) return waited
  const read = waited.outcome.open_asks
  if (read === undefined || read === null) {
    return { reason: "the process that reads with this machine's device login read no open asks" }
  }
  if ("failure" in read) return { reason: read.failure }
  return { snapshot: read.snapshot, asOf: read.as_of ?? undefined }
}

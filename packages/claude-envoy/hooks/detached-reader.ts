// The session's detached reader: `session-hook.js answers-refresh <session> <cwd> --host <host>`,
// one process per session at a time, which reads Dispatch in a hook's place and leaves what it
// read in `answers-refresh.json` of the session's Dispatch state directory. A hook hands it two
// kinds of read: one whose `!` token command the answers hook does not run, and every read whose
// credential is a trade of this machine's device login. Such a trade may refresh the login, which
// spends its refresh token and holds the login's lock until the answer is kept, and a hook's own
// process can be ended at any moment by its host (Codex sends SIGKILL to the hook's process group
// on a timeout and on a cancel, codex-rs/hooks/src/engine/command_runner.rs `ProcessTreeGuard`; a
// run of Claude Code 2.1.332 to 2.1.352 sent SIGTERM at a hook's timeout to every process whose
// parent chain leads to the hook, a setsid child included). So the reader is started through a
// one-line `bun -e` that starts it in a session of its own, with no stdio, and exits: the reader
// is then no process of the hook's tree, its group or its session.

import { readFileSync, rmSync, statSync, writeFileSync } from "node:fs"
import { dirname, extname, join } from "node:path"
import { fileURLToPath } from "node:url"
import type { OpenAsksResponse } from "@legion/contracts"
import type { ActiveDispatchConfig } from "@legion/envoy-client/dispatch-config"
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
/** The age past which a reader lock is no reader's, whatever pid it holds: past a reader's longest
 *  read, a 10 s token command and a 10 s read after bun's start-up. A reader lets go of it before
 *  it waits out a trade of the device login, so that wait is not in it. */
const READER_LOCK_STALE_MS = 30_000

const OpenAsksOutcome = z.union([
  z.object({
    snapshot: z.custom<OpenAsksResponse>(
      (value) =>
        typeof value === "object" && value !== null && "asks" in value && Array.isArray(value.asks),
    ),
    as_of: z.string().nullable(),
  }),
  z.object({ failure: z.string() }),
])

export const ReaderOutcome = z.object({
  /** When the reader finished (epoch ms): a hook takes only an outcome from after it started. */
  finished_at: z.number(),
  /** The Dispatch URL the reader targeted, as `sessionDispatchUrl` resolves it, the URL the hook
   *  compares with, whether or not the token command then failed; null when envoy.json names none.
   *  A hook takes only an outcome read for the URL envoy.json names to it. */
  dispatch_url: z.string().nullable(),
  text: z.string().nullable(),
  // Owner-only output of this bundle. Keep the structured source, never filter rendered words.
  // Both keys are absent from an outcome a reader that kept the list's words alone wrote
  // (`refreshedAnswers`).
  snapshot: z.custom<SessionAnswersSnapshot>(isSessionAnswersSnapshot).nullable().optional(),
  reason: z.string().nullable().optional(),
  /** `readSessionAnswers`' notice that the Dispatch has no answers route, which the hook writes to
   *  stderr; null or absent when the read gave none. */
  notice: z.string().nullable().optional(),
  /** The session's open asks, read only on the device-login route, where every hook hands the
   *  reader its read: the snapshot and the cut Dispatch answered at, or why the read failed. */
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

export function readerOutcome(file: string, since: number): ReaderOutcome | undefined {
  let value: unknown
  try {
    value = JSON.parse(readFileSync(file, "utf8"))
  } catch {
    return undefined
  }
  const outcome = ReaderOutcome.safeParse(value)
  return outcome.success && outcome.data.finished_at >= since ? outcome.data : undefined
}

/** What the one-line starter runs: the reader, in a session of its own with no stdio, its pid on
 *  the starter's stdout, and then the starter's own exit, which takes the reader out of the
 *  hook's process tree. */
const START_DETACHED =
  'const reader = Bun.spawn(process.argv.slice(1), { stdin: "ignore", stdout: "ignore", stderr: "ignore", detached: true }); reader.unref(); await Bun.write(Bun.stdout, String(reader.pid))'

/** Starts the session's reader, running `entry` (this bundle, `session-hook.js`), through the
 *  starter, and answers its pid once the starter has exited; undefined where the starter named
 *  none. */
export async function startReader(
  entry: string,
  session: string,
  cwd: string,
  host: string,
): Promise<number | undefined> {
  const starter = Bun.spawn(
    [
      process.execPath,
      "-e",
      START_DETACHED,
      "--",
      process.execPath,
      entry,
      "answers-refresh",
      session,
      cwd,
      "--host",
      host,
    ],
    { stdin: "ignore", stdout: "pipe", stderr: "ignore" },
  )
  const [named] = await Promise.all([new Response(starter.stdout).text(), starter.exited])
  const pid = Number(named)
  return Number.isSafeInteger(pid) && pid > 0 ? pid : undefined
}

/** The reader's bundle beside the module at `moduleUrl`: `session-hook.js` beside a bundle of
 *  `dist/`, `session-hook.ts` beside this source. */
export function readerEntryBeside(moduleUrl: string): string {
  const module = fileURLToPath(moduleUrl)
  return join(dirname(module), `session-hook${extname(module)}`)
}

/** Whether a hook leaves its read of Dispatch as `dispatch` to the reader: where the credential is
 *  the broker's and its trade spends this machine's device login (`ActiveDispatchConfig.broker`),
 *  and, failing closed, where envoy-client could not tell, which the hook says on stderr. */
export function leavesReadToReader(dispatch: ActiveDispatchConfig): boolean {
  const deviceLogin = dispatch.broker?.deviceLogin
  if (deviceLogin === undefined || deviceLogin === false) return false
  if (deviceLogin !== true) {
    process.stderr.write(
      `envoy: whether Dispatch's broker credential trades this machine's device login could not be told (${deviceLogin.unknown}), so a process of its own reads Dispatch\n`,
    )
  }
  return true
}

/** What the reader read of the session's open asks for a hook, or why the hook has none. */
export type OpenAsksRead =
  | { readonly snapshot: OpenAsksResponse; readonly asOf: string | undefined }
  | { readonly reason: string }

/**
 * The session's open asks as the reader reads them for a hook whose read it takes
 * (`leavesReadToReader`): starts the reader unless one runs, and waits up to `waitMs` for an
 * outcome written after this call began and read for `dispatchUrl`. Past `waitMs`, or for an
 * outcome of another Dispatch, the hook gets a reason and no snapshot: an older snapshot could
 * name an ask a person has since answered.
 */
export async function openAsksFromReader(options: {
  readonly entry: string
  readonly session: string
  readonly cwd: string
  readonly host: string
  readonly dispatchUrl: string
  readonly waitMs: number
}): Promise<OpenAsksRead> {
  const startedAt = Date.now()
  const by = performance.now() + options.waitMs
  let directory: string
  try {
    directory = sessionDirectory(process.env, options.session)
  } catch (error) {
    return { reason: messageFor(error) }
  }
  if (!readerLockHeld(join(directory, READER_LOCK))) {
    await startReader(options.entry, options.session, options.cwd, options.host)
  }
  const file = join(directory, READER_OUTCOME)
  for (;;) {
    const outcome = readerOutcome(file, startedAt)
    if (outcome !== undefined) {
      if (outcome.dispatch_url !== options.dispatchUrl) {
        return {
          reason: "the process that reads with this machine's device login read another Dispatch",
        }
      }
      const read = outcome.open_asks
      if (read === undefined || read === null) {
        return {
          reason: "the process that reads with this machine's device login read no open asks",
        }
      }
      if ("failure" in read) return { reason: read.failure }
      return { snapshot: read.snapshot, asOf: read.as_of ?? undefined }
    }
    const left = by - performance.now()
    if (left <= 0) {
      return {
        reason: `the read with this machine's device login, which a process of its own makes, had not finished within ${options.waitMs} ms`,
      }
    }
    await Bun.sleep(Math.min(READER_POLL_MS, left))
  }
}

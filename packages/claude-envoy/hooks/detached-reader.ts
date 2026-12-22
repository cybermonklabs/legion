// The session's detached reader: `session-hook.js answers-refresh <session> <cwd> --host <host>`,
// one process per session at a time, which reads Dispatch in a hook's place and leaves what it
// read in `answers-refresh.json` of the session's Dispatch state directory. A hook hands it two
// kinds of read: one whose `!` token command the answers hook does not run, and every read whose
// credential is a trade of this machine's device login. Such a trade may refresh the login, which
// spends its refresh token and holds the login's lock until the answer is kept, and a hook's own
// process can be ended at any moment by its host. Codex sends SIGKILL to the hook's process group
// on a timeout and on a cancel (from its source: codex-rs/hooks/src/engine/command_runner.rs,
// `ProcessTreeGuard`). Runs of Claude Code 2.1.332, 2.1.336, 2.1.339, 2.1.347, 2.1.351 and 2.1.352
// sent SIGTERM at a hook's timeout to every process whose parent chain led to the hook, a setsid
// child included. So a reader for a device-login read is started through a one-line `bun -e` that
// starts it in a session of its own, with no stdio, and exits: the reader is then no process of
// the hook's tree, group or session. A reader for a `!` command alone trades nothing that a kill
// could cut, and is started directly.

import { mkdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs"
import { dirname, extname, join } from "node:path"
import { fileURLToPath } from "node:url"
import type { OpenAsksResponse } from "@legion/contracts"
import { urlForText } from "@legion/contracts/log-text"
import type { ActiveDispatchConfig } from "@legion/envoy-client/dispatch-config"
import { AnswerCut, DispatchClient } from "@legion/envoy-client/dispatch-http"
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import {
  isSessionAnswersSnapshot,
  type SessionAnswersSnapshot,
} from "@legion/envoy-client/session-answers"
import { z } from "zod"
import { endOnceWritten, holdsDeviceLoginLock } from "./end-once-written"

export const ANSWERS_REFRESH = "answers-refresh"
export const READER_POLL_MS = 20
/** The age past which a reader lock is no reader's, whatever pid it holds: past a reader's longest
 *  read, a 10 s token command and a 10 s read after bun's start-up. A reader lets go of it before
 *  it waits out a trade of the device login, so that wait is not in it. */
const READER_LOCK_STALE_MS = 30_000

/** What a hook's reason calls a read of the device login it left to the reader. */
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

export const ReaderStamp = z.object({
  /** When the reader finished (epoch ms): a hook takes only an outcome from after it started. */
  finished_at: z.number(),
  /** The Dispatch URL the reader targeted, as `sessionDispatchUrl` resolves it, the URL the hook
   *  compares with, whether or not the token command then failed; null when envoy.json names none.
   *  A hook takes only an outcome read for the URL envoy.json names to it. */
  dispatch_url: z.string().nullable(),
})
type ReaderStamp = z.infer<typeof ReaderStamp>

export const ReaderOutcome = ReaderStamp.extend({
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
   *  reader its read: the snapshot and the cut Dispatch answered at, or why the read failed, and
   *  when the read began (epoch ms). A hook takes only open asks whose read began after it
   *  started: an older snapshot could name an ask a person has since answered. */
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

function takeReaderLock(lock: string): boolean {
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

function readerOutcome<Outcome extends ReaderStamp>(
  file: string,
  since: number,
  schema: z.ZodType<Outcome>,
): Outcome | undefined {
  let value: unknown
  try {
    value = JSON.parse(readFileSync(file, "utf8"))
  } catch {
    return undefined
  }
  const outcome = schema.safeParse(value)
  return outcome.success && outcome.data.finished_at >= since ? outcome.data : undefined
}

export function readerFiles(session: string, name: string) {
  const directory = sessionDirectory(process.env, session)
  return { directory, lock: join(directory, `${name}.lock`), file: join(directory, `${name}.json`) }
}

export async function runReader(
  name: string,
  session: string,
  read: () => Promise<ReaderStamp | undefined>,
): Promise<void> {
  // A signal must not cut a device-login trade before it can save the rotated token.
  process.on("SIGTERM", () => {
    if (!holdsDeviceLoginLock()) process.exit(143)
  })
  try {
    const { directory, lock, file } = readerFiles(session, name)
    mkdirSync(directory, { recursive: true, mode: 0o700 })
    if (!takeReaderLock(lock)) return
    try {
      const outcome = await read()
      if (outcome !== undefined) writeAtomically(file, JSON.stringify(outcome))
    } finally {
      rmSync(lock, { force: true })
    }
  } catch (error) {
    process.stderr.write(`envoy: ${name}: ${messageFor(error)}\n`)
  } finally {
    await endOnceWritten()
  }
}

export function answersReaderRequest(entry: string, session: string, cwd: string, host: string) {
  const { lock, file } = readerFiles(session, ANSWERS_REFRESH)
  return {
    command: [entry, ANSWERS_REFRESH, session, cwd, "--host", host],
    lock,
    file,
    schema: ReaderOutcome,
  }
}

/** What the one-line starter runs: the reader, in a session of its own with no stdio, its pid on
 *  the starter's stdout, and then the starter's own exit, which takes the reader out of the
 *  hook's process tree. */
const START_DETACHED =
  'const reader = Bun.spawn(process.argv.slice(1), { stdin: "ignore", stdout: "ignore", stderr: "ignore", detached: true }); reader.unref(); await Bun.write(Bun.stdout, String(reader.pid))'

/** Starts the reader command. With `leaveTree`, the starter reports its detached child's PID;
 *  otherwise the child is started directly in a session of its own. */
async function startReader(
  command: readonly string[],
  leaveTree: boolean,
): Promise<number | undefined> {
  const reader = [process.execPath, ...command]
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
  const starter = Bun.spawn([process.execPath, "-e", START_DETACHED, "--", ...reader], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "ignore",
  })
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
 *  the broker's and its trade spends this machine's device login (`ActiveDispatchConfig.broker`). */
export function leavesReadToReader(dispatch: ActiveDispatchConfig): boolean {
  return dispatch.broker?.deviceLogin === true
}

/**
 * Waits for the session's reader in a hook's place: answers its outcome once one written after
 * `since` (epoch ms), read for `dispatchUrl`, is one `accepts` takes, or a reason by `by` (a
 * `performance.now()` reading) at the latest. Starts a reader once, when none holds the session's
 * lock, so an outcome `accepts` refuses (open asks read before the hook started) is followed by
 * a read of the reader this hook started. Any error, a state directory that cannot be used or a
 * spawn that fails, is a reason: the hook still prints its line, and a starter that names no pid
 * is one at once. The start of a reader counts in `by`. `what` names the read in the reason at
 * `by`; `pause` arms each look after the first, `started` hears of the reader this hook started,
 * and `start` starts it.
 */
export async function awaitReader<Outcome extends ReaderStamp>(options: {
  readonly command: readonly string[]
  readonly lock: string
  readonly file: string
  readonly schema: z.ZodType<Outcome>
  readonly leaveTree: boolean
  readonly dispatchUrl: string
  readonly since: number
  readonly by: number
  readonly what: string
  readonly accepts?: (outcome: Outcome) => boolean
  readonly pause?: ((now: number) => number) | undefined
  readonly started?: ((pid: number) => void) | undefined
  readonly start?: typeof startReader | undefined
}): Promise<{ readonly outcome: Outcome } | { readonly reason: string }> {
  const start = options.start ?? startReader
  try {
    let ownStarted = false
    for (;;) {
      // A reader is started before the first look, so that an outcome this hook does not take, one
      // read for another Dispatch URL among them, still leaves a read of the URL named now.
      if (!ownStarted && !readerLockHeld(options.lock)) {
        ownStarted = true
        // The starter's own start-up counts in `by`, so it delays no hook's line past its bound; a
        // starter still running then starts the reader all the same, for the next hook.
        const pid = await Promise.race([
          start(options.command, options.leaveTree),
          Bun.sleep(Math.max(0, options.by - performance.now())).then(() => null),
        ])
        if (pid === undefined)
          return { reason: "the process that reads in this hook's place did not start" }
        if (pid !== null) options.started?.(pid)
      }
      const outcome = readerOutcome(options.file, options.since, options.schema)
      if (outcome !== undefined && (options.accepts?.(outcome) ?? true)) {
        if (outcome.dispatch_url !== options.dispatchUrl) {
          // The reason reaches the session's context, so it names the URL only where it is a
          // plain http(s) URL, and by a fixed phrase otherwise (`urlForText`).
          const read =
            outcome.dispatch_url === null
              ? "no Dispatch"
              : urlForText(outcome.dispatch_url, "another Dispatch URL")
          return { reason: `the refresher read ${read}, not the Dispatch envoy.json names now` }
        }
        return { outcome }
      }
      // One reading of the clock both decides that the deadline has come and arms the next look.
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

/** The session's open asks as a hook reads them, or why it has none. */
export type OpenAsksRead =
  | { readonly snapshot: OpenAsksResponse; readonly asOf: string | undefined }
  | { readonly reason: string }

/** Reads the session's open asks as `dispatch` names Dispatch, within `deadlineMs`. Under a token
 *  that carries a cut (a replayed agent's), Dispatch answers at that cut and leaves out the person
 *  an ask waits on where it rests on a default the records cannot give: `asOf` names that cut, so
 *  the summary names such a person as left out at it, as `dispatch open-asks` does. */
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

/** The session's open asks as the reader reads them for a hook whose read it takes
 *  (`leavesReadToReader`), within `waitMs` of this call: only open asks whose read began after
 *  it. `start` starts the reader. */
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
    ...answersReaderRequest(options.entry, options.session, options.cwd, options.host),
    dispatchUrl: options.dispatchUrl,
    start: options.start,
    leaveTree: true,
    since,
    by: performance.now() + options.waitMs,
    what: DEVICE_LOGIN_READ,
    accepts: (outcome) =>
      outcome.dispatch_url !== options.dispatchUrl ||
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

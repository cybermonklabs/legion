import { spawnSync } from "node:child_process"
import { processReads, procStarted } from "../session-identity"

/** How the hooks and the servers run `ps`: in one fixed environment, so the start time each prints
 *  is the same text (macOS's `ps` formats it by the locale and the time zone). */
const PS_ENV = { LC_ALL: "C", PATH: process.env["PATH"] ?? "/usr/bin:/bin", TZ: "UTC" } as const

/** The time a synchronous `ps` gets from a caller that gives it none. */
export const PS_TIMEOUT_MS = 1_000

/** What `psLater` needs of a `ps` it started. */
interface PsProcess {
  readonly stdout: ReadableStream<Uint8Array>
  readonly exited: Promise<number>
  readonly kill: (signal: NodeJS.Signals) => void
}

/** Each `ps` that `psLater` started and that has not exited. Nothing else bounds such a `ps`, so
 *  the process that started it ends it as it stops (`endPsReads`). */
const runningPs = new Set<PsProcess>()

/** How the Codex plugin runs `ps` where there is no /proc (`processReads.hasProc`): `ps`, through
 *  `spawn` (without holding the event loop) or `spawnSync`. A test points these elsewhere to run the
 *  no-/proc path on a host that has /proc. */
export const psReads = {
  ps: "ps",
  spawn: (argv: string[]): PsProcess =>
    Bun.spawn(argv, { env: PS_ENV, stderr: "ignore", stdout: "pipe" }),
  spawnSync,
}

/** What one `ps` call gave: its output, or why it gave none. */
export type PsOutcome = { readonly stdout: string } | { readonly failure: string }

/** Where there is /proc, a pid it does not list is a process gone, and no `ps` runs for it. */
function noProcEntry(pid: number): PsOutcome | undefined {
  return processReads.hasProc
    ? { failure: `process ${pid} has no ${processReads.proc} entry` }
    : undefined
}

/** Runs `ps -o <field>= -p <pid>` and waits for it, giving it `psTimeoutMs`. */
export function psNow(field: string, pid: number, psTimeoutMs = PS_TIMEOUT_MS): PsOutcome {
  const gone = noProcEntry(pid)
  if (gone !== undefined) return gone
  if (psTimeoutMs <= 0) return { failure: "no time was left to run ps" }
  const ps = psReads.spawnSync(psReads.ps, ["-o", `${field}=`, "-p", String(pid)], {
    encoding: "utf8",
    env: PS_ENV,
    timeout: psTimeoutMs,
  })
  return psOutcome(ps.status, ps.stdout ?? "", ps.error, psTimeoutMs)
}

/** Runs `ps -o <field>= -p <pid>` for a caller with no deadline: without holding the event loop,
 *  given as long as it takes, until the process stops (`endPsReads`). A `ps` that cannot be started
 *  (`ENOENT`, `EAGAIN`, `EMFILE`) is a failure named, never a rejection. */
export async function psLater(field: string, pid: number): Promise<PsOutcome> {
  const gone = noProcEntry(pid)
  if (gone !== undefined) return gone
  try {
    const ps = psReads.spawn([psReads.ps, "-o", `${field}=`, "-p", String(pid)])
    runningPs.add(ps)
    try {
      const [stdout, status] = await Promise.all([new Response(ps.stdout).text(), ps.exited])
      return psOutcome(status, stdout, undefined, undefined)
    } finally {
      runningPs.delete(ps)
    }
  } catch (error) {
    return {
      failure: `ps could not run: ${error instanceof Error ? error.message : String(error)}`,
    }
  }
}

/** Ends each `ps` that `psLater` started and that still runs, and waits until each has exited: the
 *  server and the standby call it as they stop, so no `ps` outlives them. A read it ends answers
 *  as a `ps` that failed. */
export async function endPsReads(): Promise<void> {
  const running = [...runningPs]
  for (const ps of running) ps.kill("SIGKILL")
  await Promise.all(running.map((ps) => ps.exited))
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
 *  it replaced exiting. `ps` gets `psTimeoutMs`: a hook gives it what its own deadline leaves
 *  (`hookDeadline`), since on a loaded host `ps` can take seconds and a start not read in time is a
 *  session not recorded; a caller that gives none gets `PS_TIMEOUT_MS`. Undefined where neither can
 *  be read in that time, telling `why`. Two processes that had one id never share it. */
export function processStarted(
  pid: number,
  psTimeoutMs = PS_TIMEOUT_MS,
  why: (failure: string) => void = () => {},
): string | undefined {
  return procStarted(pid) ?? psStarted(psNow("lstart", pid, psTimeoutMs), why)
}

/** When process `pid` started, for a caller with no deadline (a server): as `processStarted`, but
 *  `ps` runs without holding the event loop and is given as long as it takes (`psLater`), so a
 *  slow `ps` costs a wait and never the start; the caller bounds that wait by its own facts. */
export async function processStartedLater(pid: number): Promise<string | undefined> {
  return procStarted(pid) ?? psStarted(await psLater("lstart", pid), () => {})
}

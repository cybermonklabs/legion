import { spawnSync } from "node:child_process"
import { readFileSync } from "node:fs"
import { processExists, processReads, procStarted, procStat } from "../session-identity"

const PS_ENV = { LC_ALL: "C", PATH: process.env["PATH"] ?? "/usr/bin:/bin", TZ: "UTC" } as const

export const PS_TIMEOUT_MS = 1_000

interface PsProcess {
  readonly stdout: ReadableStream<Uint8Array>
  readonly exited: Promise<number>
  readonly kill: (signal: NodeJS.Signals) => void
}

const runningPs = new Set<PsProcess>()

let psReadsStopped: Promise<void> | undefined

const STOPPING: PsOutcome = { failure: "the process is stopping" }

export const psReads = {
  ps: "ps",
  spawn: (argv: string[]): PsProcess =>
    Bun.spawn(argv, { env: PS_ENV, stderr: "ignore", stdout: "pipe" }),
  spawnSync,
}

export type PsOutcome = { readonly stdout: string } | { readonly failure: string }

function noProcEntry(pid: number): PsOutcome | undefined {
  return processReads.hasProc
    ? { failure: `process ${pid} has no ${processReads.proc} entry` }
    : undefined
}

export function psNow(field: string, pid: number, psTimeoutMs = PS_TIMEOUT_MS): PsOutcome {
  const gone = noProcEntry(pid)
  if (gone !== undefined) return gone
  if (psTimeoutMs <= 0) return { failure: "no time was left to run ps" }
  const ps = psReads.spawnSync(psReads.ps, ["-o", `${field}=`, "-p", String(pid), "-ww"], {
    encoding: "utf8",
    env: PS_ENV,
    timeout: psTimeoutMs,
  })
  return psOutcome(ps.status, ps.stdout ?? "", ps.error, psTimeoutMs)
}

export async function psLater(field: string, pid: number): Promise<PsOutcome> {
  if (psReadsStopped !== undefined) return STOPPING
  const gone = noProcEntry(pid)
  if (gone !== undefined) return gone
  try {
    const ps = psReads.spawn([psReads.ps, "-o", `${field}=`, "-p", String(pid), "-ww"])
    runningPs.add(ps)
    try {
      const [stdout, status] = await Promise.all([new Response(ps.stdout).text(), ps.exited])
      if (psReadsStopped !== undefined) return STOPPING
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

export function stopPsReads(): Promise<void> {
  if (psReadsStopped === undefined) {
    const running = [...runningPs]
    for (const ps of running) ps.kill("SIGKILL")
    psReadsStopped = Promise.all(running.map((ps) => ps.exited)).then(() => undefined)
  }
  return psReadsStopped
}

const processStop = new AbortController()

export function beginStop(): Promise<void> {
  const psEnded = stopPsReads()
  processStop.abort()
  return psEnded
}

export function onStop(step: () => void): void {
  if (processStop.signal.aborted) step()
  else processStop.signal.addEventListener("abort", step, { once: true })
}

export function stopOnSignals(): void {
  for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"] as const) {
    const handle = (): void => {
      if (!processStop.signal.aborted) {
        void beginStop()
        return
      }
      void stopPsReads().then(() => {
        process.off(signal, handle)
        process.kill(process.pid, signal)
      })
    }
    process.on(signal, handle)
  }
}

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

function psStarted(outcome: PsOutcome, why: (failure: string) => void): string | undefined {
  if ("stdout" in outcome) return `ps:${outcome.stdout}`
  why(outcome.failure)
  return undefined
}

export function processStarted(
  pid: number,
  psTimeoutMs = PS_TIMEOUT_MS,
  why: (failure: string) => void = () => {},
): string | undefined {
  return procStarted(pid) ?? psStarted(psNow("lstart", pid, psTimeoutMs), why)
}

export async function processStartedLater(pid: number): Promise<string | undefined> {
  return procStarted(pid) ?? psStarted(await psLater("lstart", pid), () => {})
}

export interface ProcessIdentity {
  readonly pid: number
  readonly started: string
}

export function processIdentity(pid: number): ProcessIdentity {
  let failure = "no start was read"
  const started = processStarted(pid, PS_TIMEOUT_MS, (why) => {
    failure = why
  })
  if (started === undefined) throw new Error(`process ${pid} cannot be named: ${failure}`)
  return { pid, started }
}

export function endProcess({ pid, started }: ProcessIdentity): boolean {
  if (/^[XZ]/.test(procStat(pid)?.[0] ?? "") || processStarted(pid) !== started) return false
  try {
    process.kill(pid, "SIGTERM")
    return true
  } catch {
    return false
  }
}

export async function hasProcessEnded({ pid, started }: ProcessIdentity): Promise<boolean> {
  if (!processExists(pid)) return true
  let state = procStat(pid)?.[0]
  if (state === undefined) {
    const read = await psLater("stat", pid)
    if ("stdout" in read) state = read.stdout
  }
  if (state !== undefined && /^[XZ]/.test(state)) return true
  const now = await processStartedLater(pid)
  return now !== undefined && now !== started
}

const USER_HZ = 100

function procStartTime(pid: number): number | undefined {
  const ticks = Number(procStarted(pid))
  if (!Number.isSafeInteger(ticks)) return undefined
  try {
    const uptime = Number(readFileSync(`${processReads.proc}/uptime`, "utf8").split(" ")[0])
    const at = Date.now() - (uptime - ticks / USER_HZ) * 1_000
    return Number.isFinite(at) ? at : undefined
  } catch {
    return undefined
  }
}

function psStartTime(outcome: PsOutcome): number | undefined {
  const at = "stdout" in outcome ? Date.parse(`${outcome.stdout} UTC`) : Number.NaN
  return Number.isFinite(at) ? at : undefined
}

export async function processStartTime(pid: number): Promise<number | undefined> {
  return procStartTime(pid) ?? psStartTime(await psLater("lstart", pid))
}

export function processStartedAt(pid: number, now: number): number {
  const at = procStartTime(pid) ?? psStartTime(psNow("lstart", pid))
  return at !== undefined && at >= 0 && at <= now ? Math.floor(at) : now
}

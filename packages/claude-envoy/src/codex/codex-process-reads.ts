import { spawnSync } from "node:child_process"
import { readFileSync } from "node:fs"
import { processReads, procStarted } from "../session-identity"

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
  const ps = psReads.spawnSync(psReads.ps, ["-o", `${field}=`, "-p", String(pid)], {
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
    const ps = psReads.spawn([psReads.ps, "-o", `${field}=`, "-p", String(pid)])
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

const PS_START = /^\w{3} (\w{3}) +(\d{1,2}) (\d{2}):(\d{2}):(\d{2}) (\d{4})$/
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]

export function processStartedAt(pid: number): number | undefined {
  const ticks = Number(procStarted(pid))
  if (Number.isSafeInteger(ticks)) {
    try {
      const uptime = Number(readFileSync(`${processReads.proc}/uptime`, "utf8").split(" ")[0])
      if (Number.isFinite(uptime)) return Math.round(Date.now() - uptime * 1_000) + ticks * 10
    } catch {
      return undefined
    }
  }
  const ps = psNow("lstart", pid)
  const start = "stdout" in ps ? PS_START.exec(ps.stdout) : null
  if (start === null) return undefined
  const [, month = "", day, hours, minutes, seconds, year] = start
  const monthIndex = MONTHS.indexOf(month)
  if (monthIndex === -1) return undefined
  return Date.UTC(
    Number(year),
    monthIndex,
    Number(day),
    Number(hours),
    Number(minutes),
    Number(seconds),
  )
}

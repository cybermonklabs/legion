import { afterAll, afterEach } from "bun:test"
import { readFileSync } from "node:fs"
import { messageFor } from "@legion/envoy-client/errors"
import { parseProcStat } from "@legion/test-fixtures/process-end"
import { settled } from "@legion/test-fixtures/wait"

export type Release = () => Promise<void>

export const UNCANCELLABLE = "the call keeps running: node:fs/promises gives it no cancel"

interface Held {
  readonly row: unknown[]
  readonly skipped: unknown[]
}

const held = new WeakMap<Release[], Held>()

export function rowReleases(release = releaseTogether): Release[] {
  const releases: Release[] = []
  afterEach(async () => {
    const report = held.get(releases)
    if (report !== undefined) report.skipped.push(...report.row.splice(0))
    try {
      await release(releases)
    } catch (error) {
      if (report === undefined) throw error
      report.row.push(error)
    }
  })
  return releases
}

export async function releaseTogether(releases: Release[]): Promise<void> {
  const ended = await Promise.allSettled(
    releases
      .splice(0)
      .reverse()
      .map(async (release) => release()),
  )
  throwReleaseFailures(ended.flatMap((end) => (end.status === "rejected" ? [end.reason] : [])))
}

export async function releaseInTurn(releases: Release[]): Promise<void> {
  const failures: unknown[] = []
  for (const release of releases.splice(0).reverse()) {
    try {
      await release()
    } catch (error) {
      failures.push(error)
    }
  }
  throwReleaseFailures(failures)
}

function throwReleaseFailures(failures: readonly unknown[]): void {
  if (failures.length === 1) throw failures[0]
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} of the row's releases failed`)
  }
}

export function reportReleaseFailures(releases: Release[]): void {
  const report: Held = { row: [], skipped: [] }
  held.set(releases, report)
  afterEach(() => {
    const failures = report.row.splice(0)
    if (failures.length > 0) throw failures[0]
  })
  afterAll(() => {
    const lost = [...report.skipped.splice(0), ...report.row.splice(0)]
    if (lost.length > 0) {
      throw new AggregateError(lost, "release failures whose report a failed afterEach skipped")
    }
  })
}

interface Naming {
  readonly state?: () => string
  readonly abandoned?: string
}

export async function settledNaming<T>(
  what: string,
  promise: Promise<T>,
  { state, abandoned }: Naming = {},
): Promise<T> {
  const tail = (): string => (state === undefined ? "" : `; ${state()}`)
  const outcome = promise.then(
    (value) => ({ value }),
    (error: unknown) => ({ error }),
  )
  const ended = await settled(what, outcome).catch((error: unknown) => {
    const left = abandoned === undefined ? "" : `; ${abandoned}`
    throw new Error(`${messageFor(error)}${left}${tail()}`, { cause: error })
  })
  if ("error" in ended) {
    throw new Error(`${what} failed: ${messageFor(ended.error)}${tail()}`, { cause: ended.error })
  }
  return ended.value
}

export function processState(pid: number): string {
  const state = procFile(pid, "stat", (text) => parseProcStat(text).state)
  const wchan = procFile(pid, "wchan", (text) => text.trim())
  return `/proc/${pid}/stat state ${state}; /proc/${pid}/wchan ${wchan}`
}

function procFile(pid: number, file: string, read: (text: string) => string): string {
  try {
    return read(readFileSync(`/proc/${pid}/${file}`, "utf8")) || "empty"
  } catch (error) {
    return `unreadable (${messageFor(error)})`
  }
}

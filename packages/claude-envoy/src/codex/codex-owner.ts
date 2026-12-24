import { readFileSync } from "node:fs"
import { access, link, mkdir, readdir, readFile, rm, stat, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { procStarted } from "../session-identity"
import { processStarted, processStartedLater } from "./codex-process-reads"

export interface CodexServerEntry {
  readonly seq: number
  readonly pid: number
  readonly started: string | null
  readonly standby?: true
}

export function codexServersDirectory(stateDirectory: string, codexPid: number): string {
  return join(stateDirectory, "codex-servers", String(codexPid))
}

const ENTRY_NAME = /^(\d+)\.json$/

const TEMPORARY_NAME = /^\.\d+\.\d+\.tmp$/

function entryName(entry: { readonly seq: number }): string {
  return `${entry.seq}.json`
}

export async function registerServer(
  directory: string,
  pid: number,
  started: string | null,
  list: (directory: string) => Promise<string[]> = (path) => readdir(path),
  published: (entry: CodexServerEntry) => void = () => undefined,
  standby = false,
): Promise<CodexServerEntry> {
  await mkdir(directory, { mode: 0o700, recursive: true })
  const temporary = join(directory, `.${pid}.${process.hrtime.bigint()}.tmp`)
  const server: Omit<CodexServerEntry, "seq"> = standby
    ? { pid, started, standby: true }
    : { pid, started }
  const text = JSON.stringify(server)
  try {
    await writeFile(temporary, text, { mode: 0o600 })
    let seq = Math.max(0, ...numbered(await list(directory)).map(({ seq: taken }) => taken)) + 1
    for (;;) {
      try {
        await place(temporary, join(directory, entryName({ seq })), text)
        const entry: CodexServerEntry = { ...server, seq }
        published(entry)
        return entry
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error
        seq++
      }
    }
  } finally {
    await rm(temporary, { force: true })
  }
}

let linkRefused = false

async function place(temporary: string, target: string, text: string): Promise<void> {
  if (!linkRefused) {
    try {
      await link(temporary, target)
      return
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code
      if (code !== "EPERM" && code !== "ENOTSUP" && code !== "EXDEV") throw error
      linkRefused = true
    }
  }
  await writeFile(target, text, { flag: "wx", mode: 0o600 })
}

export async function unregisterServer(directory: string, self: CodexServerEntry): Promise<void> {
  const file = join(directory, entryName(self))
  const named = await readFile(file, "utf8").then(serverOf, () => undefined)
  if (named?.pid === self.pid && named.started === self.started) {
    await rm(file, { force: true })
    await rm(stoppingFile(directory, self), { force: true })
  }
}

export interface ProcessProbe {
  readonly signal: (pid: number) => void
  readonly started: (pid: number) => string | undefined
}

const startedOf = new Map<number, string>()
/** Each pid whose start `ps` is reading now, with that read's own token. `gone` takes the pid off,
 *  so a read that began before the pid exited caches nothing once it ends: its start is the old
 *  process's, and the pid may already be another's. */
const reading = new Map<number, symbol>()

const SYSTEM_PROBE: ProcessProbe = {
  signal: (pid) => process.kill(pid, 0),
  started: (pid) => {
    const known = startedOf.get(pid) ?? procStarted(pid)
    if (known !== undefined) {
      startedOf.set(pid, known)
      return known
    }
    // Off Linux: `ps` reads it without holding the event loop, and until it has, the start says
    // nothing either way (`serverAlive`), so a slow `ps` never judges a live server gone.
    if (!reading.has(pid)) {
      const token = Symbol(String(pid))
      reading.set(pid, token)
      void processStartedLater(pid).then((started) => {
        if (reading.get(pid) !== token) return
        reading.delete(pid)
        if (started !== undefined) startedOf.set(pid, started)
      })
    }
    return undefined
  },
}

/**
 * A probe for a caller that exits before a `ps` in the background would end (a hook), for which
 * `SYSTEM_PROBE`'s start off Linux would never come: it reads each start at once, giving `ps` what
 * `psTimeoutMs()` leaves at that moment (`processStarted`), and keeps each start it read for its
 * own life. A start not read in that time says nothing either way (`serverAlive`).
 */
export function deadlineProbe(psTimeoutMs: () => number): ProcessProbe {
  const read = new Map<number, string>()
  return {
    signal: (pid) => process.kill(pid, 0),
    started: (pid) => {
      const known = read.get(pid) ?? processStarted(pid, psTimeoutMs())
      if (known !== undefined) read.set(pid, known)
      return known
    },
  }
}

/** Whether `probe` finds no process at `pid`. Any probe's `ESRCH` drops the start kept for that
 *  pid, since the next process to take it has another. */
function gone(pid: number, probe: ProcessProbe): boolean {
  try {
    probe.signal(pid)
    return false
  } catch (error) {
    if (!hasErrnoCode(error, "ESRCH")) return false
    startedOf.delete(pid)
    reading.delete(pid)
    return true
  }
}

export function serverAlive(
  entry: Pick<CodexServerEntry, "pid" | "started">,
  probe: ProcessProbe = SYSTEM_PROBE,
): boolean {
  if (gone(entry.pid, probe)) return false
  const now = probe.started(entry.pid)
  return entry.started === null || now === undefined || now === entry.started
}

function numbered(names: readonly string[]): { seq: number; name: string }[] {
  return names.flatMap((name) => {
    const match = ENTRY_NAME.exec(name)
    return match === null ? [] : [{ name, seq: Number(match[1]) }]
  })
}

function serverOf(text: string): Pick<CodexServerEntry, "pid" | "started" | "standby"> | undefined {
  let parsed: { pid?: unknown; started?: unknown; standby?: unknown } | undefined
  try {
    parsed = JSON.parse(text) as { pid?: unknown; started?: unknown; standby?: unknown }
  } catch {
    return undefined
  }
  if (typeof parsed?.pid !== "number") return undefined
  const server = {
    pid: parsed.pid,
    started: typeof parsed.started === "string" ? parsed.started : null,
  }
  return parsed.standby === true ? { ...server, standby: true } : server
}

const UNREADABLE_ENTRY_MS = 5_000

async function readEntries(
  directory: string,
  probe: ProcessProbe,
  now: () => number = Date.now,
  mutation = false,
): Promise<
  | { entries: CodexServerEntry[]; publishing: boolean; held: ReadonlyMap<number, string> }
  | undefined
> {
  let names: string[]
  try {
    names = await readdir(directory)
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return { entries: [], publishing: false, held: new Map() }
    throw error
  }
  let publishing = false
  for (const name of names.filter((each) => TEMPORARY_NAME.test(each))) {
    let text: string
    try {
      text = await readFile(join(directory, name), "utf8")
    } catch (error) {
      if (mutation && !hasErrnoCode(error, "ENOENT")) throw error
      publishing = true
      break
    }
    const server = serverOf(text)
    if (server !== undefined && serverAlive(server, probe)) {
      publishing = true
      break
    }
  }
  const entries: CodexServerEntry[] = []
  const held = new Map<number, string>()
  for (const { name, seq } of numbered(names)) {
    let text: string
    try {
      text = await readFile(join(directory, name), "utf8")
    } catch (error) {
      if (mutation && !hasErrnoCode(error, "ENOENT")) throw error
      continue
    }
    const server = serverOf(text)
    if (server === undefined) {
      if (mutation && publishing) return undefined
      const written = await stat(join(directory, name)).then(
        (info) => info.mtimeMs,
        () => undefined,
      )
      if (written === undefined) continue
      if (now() - written <= UNREADABLE_ENTRY_MS) return undefined
      held.set(seq, text)
      continue
    }
    held.set(seq, text)
    entries.push({ ...server, seq })
  }
  return { entries, publishing, held }
}

export async function currentOwner(
  directory: string,
  probe: ProcessProbe = SYSTEM_PROBE,
  mutation = false,
): Promise<CodexServerEntry | undefined> {
  const seen = await readEntries(directory, probe, Date.now, mutation)
  if (seen === undefined) return undefined
  const live = seen.entries.filter((entry) => serverAlive(entry, probe))
  live.sort((a, b) => a.seq - b.seq)
  const owner = live[0]
  if (owner === undefined || !seen.publishing) return owner
  for (let seq = 1; seq < owner.seq; seq++) {
    const text = seen.held.get(seq)
    if (text === undefined) return undefined
    const now = await readFile(join(directory, entryName({ seq })), "utf8").catch(() => undefined)
    if (now !== text) return undefined
  }
  return owner
}

export function waitForOwnership(
  directory: string,
  pid: number,
  started: string | null,
  signal: AbortSignal,
  published: (entry: CodexServerEntry) => void = () => undefined,
  pollMs = 1_000,
  probe: ProcessProbe = SYSTEM_PROBE,
  warn: (text: string) => void = (text) => void process.stderr.write(`envoy-channel: ${text}\n`),
  standby = false,
): Promise<CodexServerEntry | undefined> {
  return new Promise((done) => {
    let self: CodexServerEntry | undefined
    let timer: ReturnType<typeof setTimeout> | undefined
    let failing = false
    const look = async (): Promise<void> => {
      if (signal.aborted) return done(undefined)
      const seen = await readEntries(directory, probe)
      const had = self
      if (
        seen !== undefined &&
        !seen.entries.some(
          (entry) => entry.seq === had?.seq && entry.pid === pid && entry.started === started,
        )
      ) {
        self = undefined
        if (had !== undefined) await unregisterServer(directory, had)
        self = await registerServer(directory, pid, started, undefined, undefined, standby)
        published(self)
      }
      const owner = await currentOwner(directory, probe)
      failing = false
      if (owner?.pid === pid) done(self)
      else next()
    }
    const next = (): void => {
      timer = setTimeout(() => void look().catch(failed), pollMs)
    }
    const failed = (error: unknown): void => {
      if (!failing) {
        warn(
          `this plugin server could not read or publish its entry in ${directory}, so it stands by and tries again: ${messageFor(error)}`,
        )
      }
      failing = true
      next()
    }
    signal.addEventListener("abort", () => {
      if (timer !== undefined) clearTimeout(timer)
      done(undefined)
    })
    void look().catch(failed)
  })
}

function stoppingFile(directory: string, owner: CodexServerEntry): string {
  return join(directory, `${owner.seq}.${owner.pid}.stopping`)
}

export async function markCodexServerStopping(
  directory: string,
  owner: CodexServerEntry,
): Promise<void> {
  await writeFile(stoppingFile(directory, owner), "", { mode: 0o600 })
}

export async function acceptingCodexOwner(
  directory: string,
  probe: ProcessProbe = SYSTEM_PROBE,
): Promise<CodexServerEntry | undefined> {
  const owner = await currentOwner(directory, probe)
  if (owner === undefined) return undefined
  try {
    await access(stoppingFile(directory, owner))
    return undefined
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error
    const current = await currentOwner(directory, probe)
    return current?.pid === owner.pid &&
      current.seq === owner.seq &&
      current.started === owner.started
      ? owner
      : undefined
  }
}

export async function hasStandbyServer(
  directory: string,
  self: CodexServerEntry,
  probe: ProcessProbe = SYSTEM_PROBE,
): Promise<boolean> {
  const seen = await readEntries(directory, probe)
  return seen?.entries.some((entry) => entry.pid !== self.pid && serverAlive(entry, probe)) ?? false
}

export async function hasSeparateStandby(
  directory: string,
  self: CodexServerEntry,
  probe: ProcessProbe = SYSTEM_PROBE,
): Promise<boolean> {
  const seen = await readEntries(directory, probe)
  return (
    seen?.entries.some(
      (entry) => entry.standby === true && entry.pid !== self.pid && serverAlive(entry, probe),
    ) ?? false
  )
}

export async function stillOwner(
  directory: string,
  self: CodexServerEntry,
  probe: ProcessProbe = SYSTEM_PROBE,
): Promise<boolean> {
  const owner = await currentOwner(directory, probe)
  return owner === undefined || owner.pid === self.pid
}

const mutations = new Map<string, Promise<void>>()
const unreleasedMutations = new Map<string, CodexServerEntry>()
const MUTATION_PROBE: ProcessProbe = {
  signal: (pid) => {
    process.kill(pid, 0)
    if (process.platform !== "linux") return
    let state: string | undefined
    try {
      const text = readFileSync(`/proc/${pid}/stat`, "utf8")
      state = text.slice(text.lastIndexOf(")") + 2).split(" ")[0]
    } catch {
      return
    }
    if (state === "Z" || state === "X")
      throw Object.assign(new Error("the mutation holder exited"), { code: "ESRCH" })
  },
  started: processStarted,
}

async function releaseSharedCodexMutation(directory: string): Promise<void> {
  const self = unreleasedMutations.get(directory)
  if (self === undefined) return
  const file = join(directory, entryName(self))
  const named = await readFile(file, "utf8").then(serverOf, (error: unknown) => {
    if (!hasErrnoCode(error, "ENOENT")) throw error
    return undefined
  })
  if (named?.pid === self.pid && named.started === self.started) await rm(file, { force: true })
  unreleasedMutations.delete(directory)
}

async function retrySharedCodexMutationRelease(directory: string, error: unknown): Promise<void> {
  process.stderr.write(
    `envoy-channel: could not release the shared Codex mutation ticket in ${directory}: ${messageFor(error)}. Retrying release.\n`,
  )
  for (;;) {
    await delay(100, undefined, { ref: false })
    try {
      await releaseSharedCodexMutation(directory)
      return
    } catch {}
  }
}

export async function withSharedCodexMutation<T>(
  directory: string,
  mutate: () => Promise<T>,
  signal?: AbortSignal,
  list?: (directory: string) => Promise<string[]>,
): Promise<T> {
  const previous = mutations.get(directory) ?? Promise.resolve()
  let began = false
  let released = Promise.resolve()
  const operation = previous.then(async () => {
    began = true
    signal?.throwIfAborted()
    try {
      const self = await registerServer(
        directory,
        process.pid,
        processStarted(process.pid) ?? null,
        list,
        (entry) => {
          unreleasedMutations.set(directory, entry)
        },
      )
      const waiting = signal === undefined ? undefined : { signal }
      for (;;) {
        signal?.throwIfAborted()
        const owner = await currentOwner(directory, MUTATION_PROBE, true)
        signal?.throwIfAborted()
        if (owner?.seq === self.seq && owner.pid === self.pid && owner.started === self.started)
          return await mutate()
        await delay(10, undefined, waiting)
      }
    } finally {
      try {
        await releaseSharedCodexMutation(directory)
      } catch (error) {
        released = retrySharedCodexMutationRelease(directory, error)
      }
    }
  })
  const settled = operation.then(
    () => released,
    () => released,
  )
  mutations.set(directory, settled)
  void settled.then(() => {
    if (mutations.get(directory) === settled) mutations.delete(directory)
  })
  if (signal === undefined) return operation
  const { promise, resolve, reject } = Promise.withResolvers<T>()
  const cancelled = (): void => {
    if (began) return
    signal.removeEventListener("abort", cancelled)
    reject(signal.reason)
  }
  signal.addEventListener("abort", cancelled, { once: true })
  if (signal.aborted) cancelled()
  void operation.then(
    (value) => {
      signal.removeEventListener("abort", cancelled)
      resolve(value)
    },
    (error: unknown) => {
      signal.removeEventListener("abort", cancelled)
      reject(error)
    },
  )
  return promise
}

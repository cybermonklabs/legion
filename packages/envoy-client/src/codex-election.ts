import { readdir, readFile, stat } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { hasErrnoCode } from "./errors";

export function codexPluginDataDirectory(pluginRoot: string): string | undefined {
  const plugin = dirname(pluginRoot);
  const marketplace = dirname(plugin);
  const cache = dirname(marketplace);
  const plugins = dirname(cache);
  if (basename(cache) !== "cache" || basename(plugins) !== "plugins") return undefined;
  return join(plugins, "data", `${basename(plugin)}-${basename(marketplace)}`);
}

// Both the publisher and the launcher choose the earliest live entry. A
// pending publication must not let them elect different responders.
export interface CodexServerEntry {
  readonly seq: number
  readonly pid: number
  readonly started: string | null
  readonly standby?: true
}

type IsAlive = (entry: Pick<CodexServerEntry, "pid" | "started">) => boolean;

const ENTRY_NAME = /^(\d+)\.json$/

const TEMPORARY_NAME = /^\.\d+\.\d+\.tmp$/

export function entryName(entry: { readonly seq: number }): string {
  return `${entry.seq}.json`
}

export function numbered(names: readonly string[]): { seq: number; name: string }[] {
  return names.flatMap((name) => {
    const match = ENTRY_NAME.exec(name)
    return match === null ? [] : [{ name, seq: Number(match[1]) }]
  })
}

export function serverOf(text: string): Pick<CodexServerEntry, "pid" | "started" | "standby"> | undefined {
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

export async function readEntries(
  directory: string,
  alive: IsAlive,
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
    if (server !== undefined && alive(server)) {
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

export async function electedCodexOwner(
  directory: string,
  alive: IsAlive,
  mutation = false,
): Promise<CodexServerEntry | undefined> {
  const seen = await readEntries(directory, alive, Date.now, mutation)
  if (seen === undefined) return undefined
  const live = seen.entries.filter(alive)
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

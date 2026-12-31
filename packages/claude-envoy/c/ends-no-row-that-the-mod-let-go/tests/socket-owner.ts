import { readdir, readFile, readlink } from "node:fs/promises"
import { endianness } from "node:os"
import { join } from "node:path"

interface SocketRow {
  readonly row: string
  readonly inode: string
}

const LISTED_STATES: Readonly<Record<string, true>> = {
  "01": true,
  "02": true,
  "04": true,
  "05": true,
  "08": true,
  "09": true,
  "0B": true,
}

interface Endpoint {
  readonly host: string
  readonly port: number
}

function tableAddresses(host: string): Readonly<Record<string, true>> | undefined {
  const bytes = host.split(".").map((part) => (/^\d{1,3}$/.test(part) ? Number(part) : Number.NaN))
  if (bytes.length !== 4 || bytes.some((byte) => !(byte <= 255))) return undefined
  const word = (four: readonly number[]): string =>
    (endianness() === "LE" ? [...four].reverse() : four)
      .map((byte) => byte.toString(16).padStart(2, "0").toUpperCase())
      .join("")
  const v4 = word(bytes)
  return { [v4]: true, [`0000000000000000${word([0, 0, 0xff, 0xff])}${v4}`]: true }
}

function portOf(address: string): number {
  return Number.parseInt(address.slice(address.lastIndexOf(":") + 1), 16)
}

function connectionRows(table: string, localPort: number, remote: Endpoint): SocketRow[] {
  const addresses = tableAddresses(remote.host)
  if (addresses === undefined) return []
  const rows: SocketRow[] = []
  for (const line of table.split("\n").slice(1)) {
    const fields = line.trim().split(/\s+/)
    const local = fields[1]
    const remoteField = fields[2]
    const state = fields[3]
    const inode = fields[9]
    if (
      local === undefined ||
      remoteField === undefined ||
      state === undefined ||
      inode === undefined
    ) {
      continue
    }
    if (portOf(local) !== localPort || portOf(remoteField) !== remote.port) continue
    if (addresses[remoteField.slice(0, remoteField.lastIndexOf(":")).toUpperCase()] !== true) {
      continue
    }
    if (LISTED_STATES[state] !== true) continue
    rows.push({ row: line.trim(), inode })
  }
  return rows
}

interface OwnerOptions {
  readonly expected?: number
}

export async function socketOwner(
  localPort: number,
  remote: Endpoint,
  { expected }: OwnerOptions = {},
): Promise<string> {
  if (tableAddresses(remote.host) === undefined) {
    return `unknown (${remote.host} is not an IPv4 address)`
  }
  const held = expected === undefined ? [] : await fdTargets(join("/proc", String(expected), "fd"))
  const rows: SocketRow[] = []
  const unread: string[] = []
  for (const table of ["tcp", "tcp6"]) {
    const path = join("/proc", "net", table)
    try {
      rows.push(...connectionRows(await readFile(path, "utf8"), localPort, remote))
    } catch (error) {
      unread.push(`cannot read ${path}: ${error instanceof Error ? error.message : String(error)}`)
    }
  }
  const links = new Set(
    rows.filter((each) => each.inode !== "0").map((each) => `socket:[${each.inode}]`),
  )
  if (links.size > 0) {
    const pid = held.some((target) => links.has(target)) ? expected : await highestHolder(links)
    if (pid !== undefined) {
      const comm = await readFile(join("/proc", String(pid), "comm"), "utf8").catch(() => "?")
      return `${comm.trim()} pid=${pid}`
    }
  }
  const seen = rows.length === 0 ? "no connection" : rows.map((each) => each.row).join("; ")
  return `unknown (${[seen, ...unread].join("; ")})`
}

const SCAN_BATCH = 256

async function highestHolder(links: ReadonlySet<string>): Promise<number | undefined> {
  const pids = [...new Set(await readdir("/proc").catch(() => []))]
    .filter((name) => /^\d+$/.test(name))
    .map(Number)
    .sort((a, b) => b - a)
  for (let start = 0; start < pids.length; start += SCAN_BATCH) {
    const batch = pids.slice(start, start + SCAN_BATCH)
    const holds = await Promise.all(
      batch.map(async (pid) => {
        const targets = await fdTargets(join("/proc", String(pid), "fd"))
        return targets.some((target) => links.has(target))
      }),
    )
    const pid = batch.find((_, index) => holds[index])
    if (pid !== undefined) return pid
  }
  return undefined
}

async function fdTargets(fdDirectory: string): Promise<string[]> {
  const fds = await readdir(fdDirectory).catch(() => [])
  return Promise.all(fds.map((fd) => readlink(join(fdDirectory, fd)).catch(() => "")))
}

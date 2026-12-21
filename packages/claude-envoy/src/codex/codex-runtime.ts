// A copy of a Codex plugin build outside Codex's plugin cache, which the plugin server and its
// standby work in and start their later children from.
//
// When Codex installs a plugin version, it deletes every other version's directory in its plugin
// cache, also while servers it started from one still run (README.md, "Codex CLI"). After its
// start a server runs `dist/dispatch.js` for each `dispatch` tool call and its own bundle again
// for each standby, and starts `codex queue`, `codex app-server` and `tmux` in its working
// directory, so each of those needs the build on disk for as long as the server runs.
import { createHash, randomUUID } from "node:crypto"
import {
  cp,
  lstat,
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  rename,
  rm,
  utimes,
  writeFile,
} from "node:fs/promises"
import { basename, join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { processStarted } from "../session-identity"

/** What a copy holds of the build: its bundles, and the manifest beside them, which the `dispatch`
 *  command names its release by (`dispatchCommandUserAgent` in `@legion/envoy-client`). */
const COPIED = ["dist", "package.json"] as const
/** A process that holds a copy renews its lease this often. */
const LEASE_RENEW_MS = 60 * 60 * 1000
/** A copy whose lease is this old, and that records no process that still runs, is deleted by the
 *  next server that starts. The lease keeps a copy whose process another process cannot see (one
 *  in another PID namespace); the records keep a copy whose process slept past the lease. */
const LEASE_EXPIRY_MS = 3 * 24 * 60 * 60 * 1000
/** A held copy has a file here for each process that held it, named by its pid and holding its
 *  start (`processStarted`). */
const USERS = "users"

/** The directory that holds the copies, one per build, under the plugin's state directory. */
export function codexRuntimesDirectory(stateDirectory: string): string {
  return join(stateDirectory, "runtime")
}

/** The SHA-256 of the files of `COPIED` under `root`, each by its path, in that order. */
async function digestOf(root: string): Promise<string> {
  const files: string[] = []
  for (const entry of COPIED) {
    if ((await lstat(join(root, entry))).isFile()) files.push(entry)
    else {
      for (const name of (await readdir(join(root, entry), { recursive: true })).sort()) {
        if ((await lstat(join(root, entry, name))).isFile()) files.push(join(entry, name))
      }
    }
  }
  const hash = createHash("sha256")
  for (const file of files) {
    const bytes = await readFile(join(root, file))
    hash.update(`${file}\0${bytes.length}\0`)
    hash.update(bytes)
  }
  return hash.digest("hex")
}

async function isDirectory(path: string): Promise<boolean> {
  return (await lstat(path).catch(() => undefined))?.isDirectory() === true
}

/**
 * The root of this build's copy, `<state>/runtime/<version>-<digest>/`, made now from
 * `installRoot` when there is none, and held by this process (`holdCodexRuntime`). Then every
 * other copy no process uses is deleted (`removeUnused`). Rejects when `installRoot` cannot be read
 * or copied.
 */
export async function codexRuntime(installRoot: string, stateDirectory: string): Promise<string> {
  const digest = await digestOf(installRoot)
  const runtimes = codexRuntimesDirectory(stateDirectory)
  const root = join(runtimes, `${basename(installRoot)}-${digest.slice(0, 16)}`)
  // A server deleting this copy as it is held moves it away whole, and puts it back when it finds
  // it held; a hold that finds it gone makes it again.
  for (let attempt = 1; ; attempt++) {
    await mkdir(runtimes, { recursive: true })
    if (!(await isDirectory(join(root, "dist")))) await place(installRoot, runtimes, root, digest)
    try {
      await holdCodexRuntime(root)
      if (await isDirectory(join(root, "dist"))) break
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) throw error
    }
    if (attempt === 3) throw new Error(`${root} was deleted each time it was made`)
  }
  await removeUnused(runtimes, root)
  return root
}

/** Puts a copy of `installRoot` at `root`: copied into a staging directory, checked against
 *  `digest` and renamed into place, so a copy that exists is whole. */
async function place(
  installRoot: string,
  runtimes: string,
  root: string,
  digest: string,
): Promise<void> {
  const staging = await mkdtemp(join(runtimes, ".copy-"))
  try {
    for (const entry of COPIED) {
      await cp(join(installRoot, entry), join(staging, entry), { recursive: true })
    }
    if ((await digestOf(staging)) !== digest) {
      throw new Error(`${installRoot} changed while it was copied`)
    }
    // Another process that made the same copy first leaves `root` whole, and this rename fails.
    await rename(staging, root).catch(async (error: unknown) => {
      if (!(await isDirectory(join(root, "dist")))) throw error
    })
  } finally {
    await rm(staging, { force: true, recursive: true })
  }
}

/** The copy this process holds, which it records itself in again every `LEASE_RENEW_MS`. */
let held: string | undefined
let renewal: ReturnType<typeof setInterval> | undefined

/** Records this process in the copy at `root` and renews its lease. Rejects with ENOENT when the
 *  copy is gone. */
async function record(root: string): Promise<void> {
  await mkdir(join(root, USERS)).catch((error: unknown) => {
    if (!hasErrnoCode(error, "EEXIST")) throw error
  })
  await writeFile(join(root, USERS, String(process.pid)), processStarted(process.pid) ?? "")
  const now = new Date()
  await utimes(root, now, now)
}

/**
 * Holds the copy at `root` for the rest of this process's life: records this process in it, which
 * keeps every server from deleting it while this process runs, removes the records of processes
 * that no longer run, and renews its lease. It records itself again every `LEASE_RENEW_MS`, also
 * in a copy another server made again at `root` after a deletion moved this one away (see
 * `removeUnused`). Rejects with ENOENT when the copy is gone.
 */
export async function holdCodexRuntime(root: string): Promise<void> {
  await record(root)
  held = root
  renewal ??= setInterval(() => {
    if (held !== undefined) void record(held).catch(() => undefined)
  }, LEASE_RENEW_MS)
  renewal.unref()
  const users = join(root, USERS)
  for (const name of await readdir(users)) {
    if (name !== String(process.pid) && !(await runs(join(users, name)))) {
      await rm(join(users, name), { force: true })
    }
  }
}

/** Whether the process a copy's record `file` names still runs: its pid has the start recorded. */
async function runs(file: string): Promise<boolean> {
  const started = processStarted(Number(basename(file)))
  if (started === undefined) return false
  const recorded = await readFile(file, "utf8").catch(() => undefined)
  return recorded === undefined || recorded === "" || recorded === started
}

/** Whether the copy or staging directory at `path` is unused: its lease expired, and it records
 *  no process that still runs. */
async function unused(path: string): Promise<boolean> {
  const entry = await lstat(path).catch(() => undefined)
  if (entry === undefined || entry.mtimeMs >= Date.now() - LEASE_EXPIRY_MS) return false
  const users = await readdir(join(path, USERS)).catch(() => [])
  for (const name of users) if (await runs(join(path, USERS, name))) return false
  return true
}

/**
 * Deletes each copy and staging directory in `runtimes` but `keep` that is unused. Each is first
 * moved away whole, so a server never sees part of a copy, and then looked at again: a server that
 * held it in the meantime renewed its lease, and it goes back. When another server made the copy
 * again at its path meanwhile, the moved one stays where it is, since the server that held it may
 * work in it, and a later look deletes it once it is unused.
 */
async function removeUnused(runtimes: string, keep: string): Promise<void> {
  for (const name of await readdir(runtimes)) {
    const path = join(runtimes, name)
    if (path === keep || !(await unused(path))) continue
    const moved = join(runtimes, `.gone-${randomUUID()}`)
    if (
      !(await rename(path, moved).then(
        () => true,
        () => false,
      ))
    )
      continue
    if (await unused(moved))
      await rm(moved, { force: true, recursive: true }).catch(() => undefined)
    else await rename(moved, path).catch(() => undefined)
  }
}

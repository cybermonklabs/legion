// The plugin version a Codex session runs, kept on disk while the session lives.
//
// Codex installs each version of a plugin at `<Codex home>/plugins/cache/<marketplace>/<plugin>/
// <version>`, and a session runs its hooks, and this plugin's MCP server its `dispatch` command,
// from the version it started on, read from disk at each run. An install of a newer version
// removes every other version's directory (`remove_old_plugin_versions` in Codex's plugin store,
// from 0.154.0 on): a session that started before the install lost its PostToolUse hook, and got
// its Envoy messages only when a turn ended. Codex goes on with the install when it cannot remove
// an older version, and its removal (Rust's `remove_dir_all`) stops at the first entry it cannot
// remove. So each codex process holds the version it runs: it records a hold under the plugin's
// data directory and takes every write bit off every directory of the version, which leaves its
// owner nothing to unlink there. A sweep lets a version go once no live codex process holds it:
// it gives the owner back the write bits, and removes the version where Codex runs a newer one, as
// Codex's install would have.
//
// Codex also moves the plugin's whole directory aside to replace it, on an install of the version
// it has installed (a second `codex plugin add`) and on an uninstall after 0.171.0, then removes
// what it moved, which stops at a held version. While a session holds that version and the plugin
// is still installed, the sweep moves it back; once none holds it, the sweep removes it, and the
// rest of Codex's backup directory once no held version is left in it.
//
// File modes do not stop root: a codex process that runs as root removes a held version all the
// same.

import type { Dirent, Stats } from "node:fs"
import { chmod, lstat, readdir, readFile, rename, rm } from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { z } from "zod"
import { processExists, processStarted } from "../session-identity"
import { writeAtomicStateFile } from "../session-state"
import { codexPluginDataDirectory } from "./codex-session-record"

/** A codex process: its id, and its start, which a later process with the same id does not share. */
export interface CodexProcess {
  readonly pid: number
  readonly started: string
}

const VersionHold = z.object({
  /** The version's directory, `<Codex home>/plugins/cache/<marketplace>/<plugin>/<version>`. */
  root: z.string().min(1),
  pid: z.number().int().positive(),
  started: z.string().min(1),
  /** The directory's device and inode when it was held, in decimal: the same directory wherever
   *  Codex moves it on the same filesystem. */
  device: z.string().min(1),
  inode: z.string().min(1),
})
export type VersionHold = z.infer<typeof VersionHold>

interface HoldFile {
  readonly file: string
  readonly hold: VersionHold
}

const WRITE_BITS = 0o222

/** How deep under `plugins/cache` the sweep looks for a held version Codex moved aside: the
 *  deepest place Codex moves one is `<marketplace>/.plugin-backup-<random>/entry/<version>`. */
const MOVED_DEPTH = 4

/** Codex's names for the directory it moves a plugin's directory into before it removes it:
 *  `plugin-backup-*` up to 0.171.0, `.plugin-backup-*` after. */
const CODEX_BACKUP = /^\.?plugin-backup-/

/** A name Codex reads as a version (`validate_plugin_version_segment`). */
const VERSION_NAME = /^(?!\.{1,2}$)[A-Za-z0-9._+-]+$/

/** A version Codex compares as semver (the semver crate's `Version::parse`). */
const SEMVER =
  /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-(0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$/

/** The directory the holds on the versions of the plugin whose data directory is `pluginData`
 *  live in, one file per codex process and version. */
export function versionHoldsDirectory(pluginData: string): string {
  return join(pluginData, "version-holds")
}

/**
 * Holds `root`, the version of the plugin that codex process `holder` runs, until that process
 * ends, then sweeps (`sweepCodexPluginVersions`). Does nothing for a root that is not a Codex
 * install (a checkout, a `--plugin-dir`), whose files are a person's own.
 */
export async function holdCodexPluginVersion(
  root: string,
  pluginData: string,
  holder: CodexProcess,
  warn: (text: string) => void,
): Promise<void> {
  if (codexPluginDataDirectory(root) === undefined) return
  if (process.getuid?.() === 0) {
    warn(
      "codex runs as root, which file modes do not stop: an install of a newer version of this plugin removes the version this session runs",
    )
  }
  const identity = await lstat(root, { bigint: true })
  const hold: VersionHold = {
    root,
    pid: holder.pid,
    started: holder.started,
    device: String(identity.dev),
    inode: String(identity.ino),
  }
  await writeAtomicStateFile(
    join(versionHoldsDirectory(pluginData), `${holder.pid}-${basename(root)}.json`),
    `${JSON.stringify(hold)}\n`,
  )
  await seal(root)
  await sweepCodexPluginVersions(pluginData)
}

/**
 * Keeps each version a live codex process holds whole at its install path, and lets the rest go.
 * `alive` answers whether a hold's codex process still runs (a seam for the tests).
 */
export async function sweepCodexPluginVersions(
  pluginData: string,
  alive: (hold: VersionHold) => boolean = holderAlive,
): Promise<void> {
  const directory = versionHoldsDirectory(pluginData)
  const byRoot = new Map<string, HoldFile[]>()
  for (const entry of await readHolds(directory)) {
    byRoot.set(entry.hold.root, [...(byRoot.get(entry.hold.root) ?? []), entry])
  }
  for (const [root, group] of byRoot) {
    const ended = group.filter(({ hold }) => !alive(hold))
    if (ended.length < group.length) {
      for (const { file } of ended) await rm(file, { force: true })
      await keepHeld(root, group)
    } else await letGo(root, group, directory, alive)
  }
}

/** Whether the codex process of `hold` still runs. A process whose start cannot be read, or reads
 *  the other way (`ps` and /proc write one start differently), counts as running while its id is
 *  taken. The id is asked first: `processStarted` of an ended process waits on `ps`. */
function holderAlive(hold: VersionHold): boolean {
  if (!processExists(hold.pid)) return false
  const started = processStarted(hold.pid)
  if (started === undefined || started.startsWith("ps:") !== hold.started.startsWith("ps:"))
    return true
  return started === hold.started
}

/** The holds in `directory`. One that does not parse is left alone and not counted. */
async function readHolds(directory: string): Promise<HoldFile[]> {
  let names: string[]
  try {
    names = await readdir(directory)
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  }
  const holds: HoldFile[] = []
  // The atomic writer's temporary files end in `.tmp`.
  for (const name of names.filter((each) => each.endsWith(".json"))) {
    const file = join(directory, name)
    let text: string
    try {
      text = await readFile(file, "utf8")
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue
      throw error
    }
    let parsed: unknown
    try {
      parsed = JSON.parse(text)
    } catch {
      continue
    }
    const hold = VersionHold.safeParse(parsed)
    if (hold.success) holds.push({ file, hold: hold.data })
  }
  return holds
}

/** Keeps a version a live codex process holds sealed at `root`, and moves it back there when
 *  Codex moved the plugin's directory aside and the plugin is still installed. */
async function keepHeld(root: string, group: readonly HoldFile[]): Promise<void> {
  const here = await lstatOrNone(root)
  if (here?.isDirectory()) {
    await seal(root)
    return
  }
  // Without the plugin's directory the plugin is uninstalled: the held copy stays where Codex
  // moved it until no session holds it.
  if (here !== undefined || (await lstatOrNone(dirname(root)))?.isDirectory() !== true) return
  const [moved] = await findMoved(root, group)
  if (moved === undefined) return
  // Moving a directory to another parent rewrites its `..`, which takes its own write bit.
  await chmod(moved, ((await lstat(moved)).mode & 0o7777) | 0o200)
  try {
    await rename(moved, root)
  } catch (error) {
    // Another sweep moved it back first.
    if (["ENOENT", "EEXIST", "ENOTEMPTY"].some((code) => hasErrnoCode(error, code))) return
    throw error
  }
  await seal(root)
  await removeSpentBackup(moved)
}

/**
 * Lets a version no live codex process holds go: removes each copy of it Codex moved aside, gives
 * the owner back the write bits at `root`, and removes it there too where Codex runs a newer
 * version. A codex process that holds it while this runs keeps it: the holds are read again after
 * the write bits are back, and a new one seals it again.
 */
async function letGo(
  root: string,
  group: readonly HoldFile[],
  directory: string,
  alive: (hold: VersionHold) => boolean,
): Promise<void> {
  for (const moved of await findMoved(root, group)) {
    await removeTree(moved)
    await removeSpentBackup(moved)
  }
  if ((await lstatOrNone(root))?.isDirectory()) {
    await unseal(root)
    const raced = (await readHolds(directory)).some(({ hold }) => hold.root === root && alive(hold))
    if (raced) await seal(root)
    else if (!(await isActiveVersion(root))) await removeTree(root)
  }
  for (const { file } of group) await rm(file, { force: true })
}

/**
 * Each copy of the version at `root` that Codex moved aside with the plugin's directory and that
 * is still held: a directory under `plugins/cache` named as the version, with the device and inode
 * one of `group`'s holds recorded, and no write bits, which no directory of Codex's own lacks.
 */
async function findMoved(root: string, group: readonly HoldFile[]): Promise<string[]> {
  const identities = new Set(group.map(({ hold }) => `${hold.device}:${hold.inode}`))
  const version = basename(root)
  const found: string[] = []
  let level = [dirname(dirname(dirname(root)))]
  for (let depth = 1; depth <= MOVED_DEPTH && level.length > 0; depth++) {
    const next: string[] = []
    for (const directory of level) {
      let entries: Dirent[]
      try {
        entries = await readdir(directory, { withFileTypes: true })
      } catch {
        continue
      }
      for (const entry of entries) {
        const path = join(directory, entry.name)
        if (!entry.isDirectory() || path === root) continue
        if (entry.name === version) {
          const stats = await lstat(path, { bigint: true }).catch(() => undefined)
          if (
            stats !== undefined &&
            identities.has(`${stats.dev}:${stats.ino}`) &&
            (Number(stats.mode) & WRITE_BITS) === 0
          ) {
            found.push(path)
            continue
          }
        }
        next.push(path)
      }
    }
    level = next
  }
  return found
}

/** Removes Codex's backup directory a held version sat in (its grandparent, named as Codex names
 *  one) once no held version is left in it: Codex meant to remove all of it, and stopped at the
 *  held one. */
async function removeSpentBackup(moved: string): Promise<void> {
  const backup = dirname(dirname(moved))
  if (!CODEX_BACKUP.test(basename(backup)) || (await holdsSealed(backup))) return
  await removeTree(backup)
}

/** Whether a directory under `directory`, or `directory` itself, has no write bits: a held
 *  version, or a part of one. */
async function holdsSealed(directory: string): Promise<boolean> {
  const stats = await lstatOrNone(directory)
  if (!stats?.isDirectory()) return false
  if ((stats.mode & WRITE_BITS) === 0) return true
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    if (entry.isDirectory() && (await holdsSealed(join(directory, entry.name)))) return true
  }
  return false
}

/** Whether the version at `root` is the one Codex runs of its plugin, as Codex picks it
 *  (`active_plugin_version`): `local` where that is installed, else the greatest version. */
async function isActiveVersion(root: string): Promise<boolean> {
  const versions = (await readdir(dirname(root), { withFileTypes: true }))
    .filter((entry) => entry.isDirectory() && VERSION_NAME.test(entry.name))
    .map((entry) => entry.name)
  const active = versions.includes("local") ? "local" : versions.sort(compareVersions).at(-1)
  return active === basename(root)
}

/** Codex's order of two versions (`compare_plugin_versions`): by semver where both parse, which
 *  puts 10.4.0 after 6.10.0, else by text. */
function compareVersions(left: string, right: string): number {
  if (SEMVER.test(left) && SEMVER.test(right)) return Bun.semver.order(left, right)
  return left < right ? -1 : left > right ? 1 : 0
}

/** Takes every write bit off `directory` and each directory under it, those under it first, so a
 *  directory found without write bits is held whole already. */
async function seal(directory: string): Promise<void> {
  const stats = await lstat(directory)
  if (!stats.isDirectory() || (stats.mode & WRITE_BITS) === 0) return
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    if (entry.isDirectory()) await seal(join(directory, entry.name))
  }
  await chmod(directory, stats.mode & 0o7777 & ~WRITE_BITS)
}

/** Gives the owner back the write bit on `directory` and each directory under it. */
async function unseal(directory: string): Promise<void> {
  const stats = await lstat(directory)
  if (!stats.isDirectory()) return
  if ((stats.mode & 0o200) === 0) await chmod(directory, (stats.mode & 0o7777) | 0o200)
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    if (entry.isDirectory()) await unseal(join(directory, entry.name))
  }
}

async function removeTree(directory: string): Promise<void> {
  await unseal(directory)
  await rm(directory, { recursive: true, force: true })
}

async function lstatOrNone(path: string): Promise<Stats | undefined> {
  try {
    return await lstat(path)
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT") || hasErrnoCode(error, "ENOTDIR")) return undefined
    throw error
  }
}

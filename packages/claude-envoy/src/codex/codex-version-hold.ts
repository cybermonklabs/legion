// The plugin version a Codex session runs, kept on disk while the session lives.
//
// Codex installs each version of a plugin at `<Codex home>/plugins/cache/<marketplace>/<plugin>/
// <version>`, and a session runs its hooks, and this plugin's MCP server its `dispatch` command,
// from the version it started on, read from disk at each run; before each hook Codex also hashes
// that directory and compares it with the approved hash. An install of a newer version removes
// every other version's directory (`remove_old_plugin_versions` in Codex's plugin store, seen on
// 0.153.1, 0.171.0 and 0.178.0). Codex goes on with the install when it cannot remove an older
// version, and its removal (Rust's `remove_dir_all`) stops at the first entry it cannot remove.
// So each codex process holds the version it runs: it records a hold under the plugin's data
// directory and takes every write bit off every directory of the version, which leaves its owner
// nothing to unlink there, so the version stays whole and byte for byte the same. A sweep lets a
// version go once no live codex process holds it: it gives the owner back the write bits, and
// removes the version where Codex runs a newer one, as Codex's install would have.
//
// Codex also moves the plugin's whole directory aside to replace it, on an install of the version
// it has installed (a second `codex plugin add`) and, from 0.178.0, on an uninstall, then removes
// what it moved, which stops at a held version. Write bits inside a version cannot stop that move
// of its parent, so the version's path is missing until the next sweep moves the held copy back;
// only a change in Codex could keep it in place. A reinstall replaces its release with that
// release's own copy, which the session then runs. Detached copies go once their holders end.
//
// File modes do not stop root: a codex process that runs as root removes a held version all the
// same.

import { randomUUID } from "node:crypto"
import type { BigIntStats } from "node:fs"
import { chmod, lstat, readdir, readFile, realpath, rename, rm, rmdir } from "node:fs/promises"
import { basename, dirname, isAbsolute, join, resolve } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { z } from "zod"
import { processExists, processStarted } from "../session-identity"
import { writeAtomicStateFile } from "../session-state"
import { withSharedCodexMutation } from "./codex-owner"
import { codexPluginDataDirectory } from "./codex-session-record"

/** A codex process: its id, and its start, which a later process with the same id does not share. */
export interface CodexProcess {
  readonly pid: number
  readonly started: string
}

const DirectoryIdentity = z.object({
  device: z.string().regex(/^\d+$/),
  inode: z.string().regex(/^\d+$/),
  birthtime: z
    .string()
    .regex(/^[1-9]\d*$/)
    .nullable(),
})
type DirectoryIdentity = z.infer<typeof DirectoryIdentity>

const VersionHold = z.object({
  /** The version's directory, `<Codex home>/plugins/cache/<marketplace>/<plugin>/<version>`. */
  root: z.string().min(1),
  pid: z.number().int().positive(),
  started: z.string().min(1),
  /** Birth time prevents a recycled inode from identifying an unrelated directory. */
  ...DirectoryIdentity.shape,
  /** Fresh copies published at the same version path by a reinstall, sealed for this session. */
  copies: z.array(DirectoryIdentity).optional(),
  /** The directory a sweep moved back after Codex moved the plugin aside: while that directory is
   *  the one at the version's path, it stays only for the sessions that hold it, and goes once they
   *  end even where Codex would run it. A fresh install of the version at the path is not it. */
  restored: DirectoryIdentity.optional(),
  /** The write bits the version's directory had before the first hold took them, which its
   *  release gives back (Codex installs with the person's umask, 0755 or 0775). */
  writeBits: z.number().int().min(0).max(0o222).optional(),
})
export type VersionHold = z.infer<typeof VersionHold>

interface HoldFile {
  readonly file: string
  readonly text: string
  readonly hold: VersionHold
}

const WRITE_BITS = 0o222

/** Codex's names for the directory it moves a plugin's directory into before it removes it:
 *  `plugin-backup-*` beside the plugin on 0.153.1 to 0.178.0, `.plugin-backup-*` on later Codex,
 *  and `.plugin-remove-*` under the cache for an uninstall from 0.178.0 (`detach_plugin`). */
const CODEX_BACKUP = /^(\.?plugin-backup-|\.plugin-remove-)/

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
 * Holds `given`, the version of the plugin that codex process `holder` runs, by its real path,
 * until that process ends, then sweeps (`sweepCodexPluginVersions`). Does nothing for a path that
 * is not a Codex install (a checkout, a `--plugin-dir`), whose files are a person's own.
 */
export async function holdCodexPluginVersion(
  given: string,
  pluginData: string,
  holder: CodexProcess,
  warn: (text: string) => void,
  signal?: AbortSignal,
  { sweepAfter = true }: { readonly sweepAfter?: boolean } = {},
): Promise<void> {
  signal?.throwIfAborted()
  if (!(await safeInstallPath(given))) return
  const root = await realpath(given)
  if (process.getuid?.() === 0) {
    warn(
      "codex runs as root, which file modes do not stop: an install of a newer version of this plugin removes the version this session runs",
    )
  }
  await withSharedCodexMutation(
    join(pluginData, "version-hold-mutations"),
    async () => {
      if (!(await safeInstallPath(root))) {
        warn(
          `the plugin version this session runs, ${given}, resolves to ${root}, outside Codex's plugin cache layout, so it is not held; an install of a newer one may remove it`,
        )
        return
      }
      const identity = await lstat(root, { bigint: true })
      if (!identity.isDirectory()) return
      if (!(await treeOnDevice(root, identity.dev))) return
      const file = join(versionHoldsDirectory(pluginData), `${holder.pid}-${basename(root)}.json`)
      const holds = await readHolds(versionHoldsDirectory(pluginData))
      const previous = holds.find(
        (entry) => entry.file === file && entry.hold.started === holder.started,
      )
      // A version a sweep moved back stays only for its sessions, a session that starts on it
      // meanwhile included.
      const restored = holds.find(
        ({ hold: other }) =>
          other.root === root &&
          other.restored !== undefined &&
          sameIdentity(other.restored, directoryIdentity(identity)),
      )?.hold.restored
      // The write bits to give back at release: the directory's own while it still has them, else
      // what the first hold on it recorded.
      const writeBits =
        Number(identity.mode) & WRITE_BITS ||
        holds.find(({ hold: other }) => other.root === root && other.writeBits !== undefined)?.hold
          .writeBits
      const hold: VersionHold = {
        root,
        pid: holder.pid,
        started: holder.started,
        ...directoryIdentity(identity),
        ...(previous === undefined
          ? {}
          : {
              copies: identitiesOf(previous.hold).filter(
                (held) => !sameIdentity(held, directoryIdentity(identity)),
              ),
            }),
        ...(restored === undefined ? {} : { restored }),
        ...(writeBits === undefined || writeBits === 0 ? {} : { writeBits }),
      }
      await writeAtomicStateFile(file, `${JSON.stringify(hold)}\n`)
      await seal(root)
      if (sweepAfter) await sweep(pluginData, holderAlive)
    },
    signal,
  )
}

/**
 * Keeps each version a live codex process holds whole at its install path, and lets the rest go.
 * `alive` answers whether a hold's codex process still runs (a seam for the tests). `ending` is a
 * codex process whose last sweep this is: a copy an uninstall left of a version only it holds goes
 * now, as no session of it can get that copy back.
 */
export async function sweepCodexPluginVersions(
  pluginData: string,
  alive: (hold: VersionHold) => boolean = holderAlive,
  signal?: AbortSignal,
  { ending }: { readonly ending?: CodexProcess } = {},
): Promise<void> {
  await withSharedCodexMutation(
    join(pluginData, "version-hold-mutations"),
    () => sweep(pluginData, alive, ending),
    signal,
  )
}

/** How long the sweep a stopping MCP server of a codex process of its own leaves behind waits for
 *  that process to end. */
export const AFTER_EXIT_WAIT_MS = 60_000

const Waiter = z.object({
  pid: z.number().int().positive(),
  started: z.string(),
  holder: z.object({ pid: z.number().int().positive(), started: z.string().min(1) }),
})

/**
 * Waits for codex process `holder` to end, then sweeps once, so the version its session ran does
 * not stay sealed, blocking an uninstall, a rollback or a removal by hand, until another session
 * starts. A stopping MCP server, or the standby of a shared app server, starts this in a detached
 * process of its own (`--codex-version-sweep`): Codex waits for that server to exit before it
 * exits itself. Gives up after `waitMs` while the process still runs; an app server's waiter has
 * no limit. One waiter waits for each codex process: a later one finds the marker of a live one
 * under the hold lock and leaves.
 */
export async function sweepAfterCodexExits(
  pluginData: string,
  holder: CodexProcess,
  waitMs = AFTER_EXIT_WAIT_MS,
): Promise<void> {
  const lock = join(pluginData, "version-hold-mutations")
  const marker = join(versionHoldsDirectory(pluginData), `${holder.pid}.waiter`)
  const self = `${JSON.stringify({ pid: process.pid, started: processStarted(process.pid) ?? "", holder })}\n`
  const claimed = await withSharedCodexMutation(
    lock,
    async () => {
      const current = Waiter.safeParse(
        await readFile(marker, "utf8").then(
          (text) => JSON.parse(text) as unknown,
          () => undefined,
        ),
      )
      if (
        current.success &&
        current.data.holder.pid === holder.pid &&
        current.data.holder.started === holder.started &&
        holderAlive(current.data)
      )
        return false
      await writeAtomicStateFile(marker, self)
      return true
    },
    AbortSignal.timeout(10_000),
  )
  if (!claimed) return
  try {
    const deadline = performance.now() + waitMs
    const poll = Number.isFinite(waitMs) ? 100 : 1_000
    while (holderAlive(holder)) {
      if (performance.now() >= deadline) return
      await Bun.sleep(poll)
    }
    await sweepCodexPluginVersions(pluginData, holderAlive, AbortSignal.timeout(10_000))
  } finally {
    await withSharedCodexMutation(
      lock,
      async () => {
        if ((await readFile(marker, "utf8").catch(() => undefined)) === self)
          await rm(marker, { force: true })
      },
      AbortSignal.timeout(10_000),
    ).catch(() => undefined)
  }
}

/** Hold publication, sealing and release share a cross-process lock, including hook/server calls.
 *  `ending`: see `sweepCodexPluginVersions`. */
async function sweep(
  pluginData: string,
  alive: (hold: VersionHold) => boolean,
  ending?: CodexProcess,
): Promise<void> {
  const directory = versionHoldsDirectory(pluginData)
  const byRoot = Map.groupBy(await readHolds(directory), ({ hold }) => hold.root)
  for (const [root, group] of byRoot) {
    const living = group.filter(({ hold }) => alive(hold))
    if (living.length > 0) {
      const lastHolderEnding =
        ending !== undefined &&
        living.every(({ hold }) => hold.pid === ending.pid && hold.started === ending.started)
      await keepHeld(root, group, living, lastHolderEnding)
      const current = (await readHolds(directory)).filter(({ hold }) => hold.root === root)
      const ended = current.filter(({ hold }) => !alive(hold))
      if (ended.length > 0) {
        const identities = new Map(
          current.flatMap(({ hold }) =>
            identitiesOf(hold).map(
              (identity) =>
                [`${identity.device}:${identity.inode}:${identity.birthtime}`, identity] as const,
            ),
          ),
        )
        for (const entry of current.filter(({ hold }) => alive(hold))) {
          await writeAtomicStateFile(
            entry.file,
            `${JSON.stringify({
              ...entry.hold,
              copies: [...identities.values()],
            })}\n`,
          )
        }
        for (const entry of ended) await removeHold(entry)
      }
    } else await letGo(root, group)
  }
  const [anyRoot] = byRoot.keys()
  if (anyRoot !== undefined) await removeAbandonedBackups(anyRoot)
}

/** How old a backup Codex left beside the plugin must be before a sweep takes it for abandoned:
 *  far longer than any install that may still move it back. */
const ABANDONED_BACKUP_MS = 10 * 60_000

/**
 * Removes what is left of this plugin in Codex's `plugin-backup-*` directories beside it, where
 * Codex 0.153.1 to 0.178.0 put a reinstalled plugin's directory, once no held version is in it and
 * no install can still be using it. Codex meant to remove all of it and stopped at a held version;
 * a removal of ours cut short (a server killed while it ran) leaves the rest to no other sweep,
 * since what is left matches no hold.
 */
async function removeAbandonedBackups(root: string): Promise<void> {
  const plugin = dirname(root)
  const marketplace = dirname(plugin)
  // With the plugin's directory gone, an install and its rollback failed, and Codex keeps the
  // backup on purpose as the only copy: it is not abandoned.
  if ((await lstatOrNone(plugin))?.isDirectory() !== true) return
  const entries = await readdir(marketplace, { withFileTypes: true }).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  for (const entry of entries) {
    if (!entry.isDirectory() || !entry.name.startsWith("plugin-backup-")) continue
    const backup = join(marketplace, entry.name)
    const detached = join(backup, basename(plugin))
    const stats = await lstatOrNone(backup)
    if (stats === undefined || Date.now() - Number(stats.mtimeMs) < ABANDONED_BACKUP_MS) continue
    if ((await lstatOrNone(detached))?.isDirectory() !== true || (await holdsSealed(detached)))
      continue
    if (!(await removeTree(detached))) continue
    await rmdir(backup).catch((error: unknown) => {
      if (!["ENOENT", "ENOTEMPTY", "EEXIST"].some((code) => hasErrnoCode(error, code))) throw error
    })
  }
}

/** Whether the codex process of `hold` still runs. A process whose start cannot be read, or reads
 *  the other way (`ps` and /proc write one start differently), counts as running while its id is
 *  taken. The id is asked first: `processStarted` of an ended process waits on `ps`. */
function holderAlive(hold: CodexProcess): boolean {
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
    if (hold.success && (await safeInstallPath(hold.data.root)))
      holds.push({ file, text, hold: hold.data })
  }
  return holds
}

/** Keeps a version a live codex process holds sealed at `root`, and moves it back there when
 *  Codex moved the plugin's directory aside and the plugin is still installed; a version moved
 *  back is marked `restored` in the holds of `living`. With `lastHolderEnding` (the only live
 *  holder is ending), a copy an uninstall left goes, as no session can get it back. */
async function keepHeld(
  root: string,
  group: readonly HoldFile[],
  living: readonly HoldFile[],
  lastHolderEnding = false,
): Promise<void> {
  if (!(await safeInstallPath(root))) return
  const here = await lstatOrNone(root)
  if (here?.isDirectory()) {
    if (!(await treeOnDevice(root, here.dev))) return
    await seal(root)
    const identity = directoryIdentity(await lstat(root, { bigint: true }))
    for (const entry of group) {
      if (identitiesOf(entry.hold).some((held) => sameIdentity(held, identity))) continue
      const hold: VersionHold = {
        ...entry.hold,
        copies: [...(entry.hold.copies ?? []), identity],
      }
      await writeAtomicStateFile(entry.file, `${JSON.stringify(hold)}\n`)
    }
    // With the version in place, the sessions run it, and no copy Codex moved aside is needed.
    for (const moved of await findMoved(root, group)) {
      if (await removeTree(moved)) await removeSpentBackup(moved, root)
    }
    return
  }
  if (here !== undefined) return
  if ((await lstatOrNone(dirname(root)))?.isDirectory() !== true) {
    // The plugin is uninstalled. While a session holds the version, a reinstall may still move the
    // copy back, so it stays; at the end of its last session, a copy in Codex's removal directory
    // (`.plugin-remove-*`, 0.178.0) goes, since no later session of the uninstalled plugin would
    // sweep it. Any other layout may be a reinstall caught half way, whose copy a session may
    // still get back.
    if (!lastHolderEnding) return
    for (const moved of await findMoved(root, group)) {
      if (!basename(dirname(dirname(moved))).startsWith(".plugin-remove-")) continue
      if (await removeTree(moved)) await removeSpentBackup(moved, root)
    }
    return
  }
  const [moved] = await findMoved(root, group)
  if (moved === undefined) return
  // Moving a directory to another parent rewrites its `..`, which takes its own write bit.
  await chmod(moved, ((await lstat(moved)).mode & 0o7777) | 0o200)
  // Marked before the move, so a move cut short cannot leave it back but unmarked.
  const restored = directoryIdentity(await lstat(moved, { bigint: true }))
  for (const entry of living) {
    await writeAtomicStateFile(entry.file, `${JSON.stringify({ ...entry.hold, restored })}\n`)
  }
  try {
    await rename(moved, root)
  } catch (error) {
    if (await matchesHeldDirectory(moved, group)) await resealMoved(moved)
    // Another sweep moved it back first.
    if (["ENOENT", "EEXIST", "ENOTEMPTY"].some((code) => hasErrnoCode(error, code))) return
    throw error
  }
  await resealMoved(root)
  await removeSpentBackup(moved, root)
}

/** Takes back the write bit a move gave the held copy at `path`: the whole tree when it lies on
 *  one filesystem, else the top directory alone, so no seal reaches into a mount. */
async function resealMoved(path: string): Promise<void> {
  const stats = await lstat(path, { bigint: true })
  if (await treeOnDevice(path, stats.dev)) await seal(path)
  else await chmod(path, Number(stats.mode) & 0o7777 & ~WRITE_BITS)
}

/** Whether the directory at `root` is the one a sweep moved back for `group`'s sessions, rather
 *  than a fresh install of the version there. */
async function movedBackHere(root: string, group: readonly HoldFile[]): Promise<boolean> {
  const here = directoryIdentity(await lstat(root, { bigint: true }))
  return group.some(({ hold }) => hold.restored !== undefined && sameIdentity(hold.restored, here))
}

/**
 * Lets a version no live codex process holds go: removes each copy of it Codex moved aside, gives
 * the owner back the write bits at `root`, and removes it there too where Codex runs a newer
 * version. Publication and removal run under the same cross-process lock.
 */
async function letGo(root: string, group: readonly HoldFile[]): Promise<void> {
  for (const moved of await findMoved(root, group)) {
    if (!(await matchesHeldDirectory(moved, group, true))) {
      if (await treeOnDevice(moved, (await lstat(moved, { bigint: true })).dev)) await unseal(moved)
      continue
    }
    if (!(await removeTree(moved))) continue
    await removeSpentBackup(moved, root)
  }
  await removeReleaseLeftovers(root, group)
  if (
    (await safeInstallPath(root)) &&
    (await matchesHeldDirectory(root, group)) &&
    (await treeOnDevice(root, (await lstat(root, { bigint: true })).dev))
  ) {
    await unseal(root, group.find(({ hold }) => hold.writeBits !== undefined)?.hold.writeBits)
    if (
      (await matchesHeldDirectory(root, group, true)) &&
      ((await movedBackHere(root, group)) || !(await isActiveVersion(root)))
    )
      await removeHeldVersion(root, group)
  }
  for (const entry of group) await removeHold(entry)
}

/** Where a release moves the version at `root` before it removes it (`removeHeldVersion`): a
 *  private entry in the marketplace's directory, on the same filesystem. */
const RELEASE_ASIDE = ".codex-envoy-release-"

/** Removes the version at `root` only while it is still the directory `group` holds: it is moved
 *  to a private entry first and checked there, so a copy Codex renames into place meanwhile (a
 *  rollback install does not take the hold lock) is never the one removed. A release killed after
 *  the move leaves that entry; the next release of `group` removes it (`removeReleaseLeftovers`). */
async function removeHeldVersion(root: string, group: readonly HoldFile[]): Promise<void> {
  const aside = join(dirname(dirname(root)), `${RELEASE_ASIDE}${randomUUID()}`)
  try {
    await rename(root, aside)
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return
    throw error
  }
  if (await matchesHeldDirectory(aside, group, true)) await removeTree(aside)
  else await rename(aside, root)
}

/** Removes each entry a killed release of the version at `root` left in the marketplace's
 *  directory: one that is the directory `group` held, by device, inode and birth time. */
async function removeReleaseLeftovers(root: string, group: readonly HoldFile[]): Promise<void> {
  const marketplace = dirname(dirname(root))
  const entries = await readdir(marketplace, { withFileTypes: true }).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  for (const entry of entries) {
    if (!entry.isDirectory() || !entry.name.startsWith(RELEASE_ASIDE)) continue
    const left = join(marketplace, entry.name)
    if (await matchesHeldDirectory(left, group, true)) await removeTree(left)
  }
}

/**
 * Each retained copy Codex detached into a recognized local backup layout, matching a recorded
 * device, inode and birth time. No other plugin entries or arbitrary cache descendants are read.
 */
async function findMoved(root: string, group: readonly HoldFile[]): Promise<string[]> {
  const plugin = dirname(root)
  const marketplace = dirname(plugin)
  const cache = dirname(marketplace)
  const found: string[] = []
  // Local reinstalls detach beside the plugin; main's local uninstall detaches at cache level.
  // Do not search other plugins, staging directories, or arbitrary descendants of the cache.
  for (const parent of [marketplace, cache]) {
    const entries = await readdir(parent, { withFileTypes: true }).catch((error: unknown) => {
      if (hasErrnoCode(error, "ENOENT")) return []
      throw error
    })
    for (const entry of entries) {
      if (!entry.isDirectory() || !CODEX_BACKUP.test(entry.name)) continue
      const backup = join(parent, entry.name)
      const detached = join(backup, entry.name.startsWith(".") ? "entry" : basename(plugin))
      if ((await lstatOrNone(detached))?.isDirectory() !== true) continue
      const moved = join(detached, basename(root))
      const stats = await lstatOrNone(moved)
      if (
        stats?.isDirectory() &&
        // A copy whose write bits are back is one a restore began and did not finish; its birth
        // time still names it.
        ((Number(stats.mode) & WRITE_BITS) === 0
          ? await matchesHeldDirectory(moved, group)
          : await matchesHeldDirectory(moved, group, true))
      )
        found.push(moved)
    }
  }
  return found
}

/** Removes only this plugin's detached entry; removes its backup container only if empty. The
 *  rest of a reinstall's backup (one beside the plugin, in the marketplace's directory) stays while
 *  the plugin's directory is missing: Codex is still in that install, and its rollback moves the
 *  backup back. An uninstall's backup, in the cache's directory, has no rollback. */
async function removeSpentBackup(moved: string, root: string): Promise<void> {
  const detached = dirname(moved)
  const backup = dirname(detached)
  if (!CODEX_BACKUP.test(basename(backup)) || (await holdsSealed(detached))) return
  if (
    dirname(backup) === dirname(dirname(root)) &&
    (await lstatOrNone(dirname(root)))?.isDirectory() !== true
  )
    return
  if ((await lstatOrNone(detached))?.isDirectory()) await removeTree(detached)
  await rmdir(backup).catch((error: unknown) => {
    if (!["ENOENT", "ENOTEMPTY", "EEXIST"].some((code) => hasErrnoCode(error, code))) throw error
  })
}

/** Whether a directory under `directory`, or `directory` itself, has no write bits: a held
 *  version, or a part of one. */
async function holdsSealed(directory: string): Promise<boolean> {
  const stats = await lstatOrNone(directory)
  if (!stats?.isDirectory()) return false
  if ((Number(stats.mode) & WRITE_BITS) === 0) return true
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    if (entry.isDirectory() && (await holdsSealed(join(directory, entry.name)))) return true
  }
  return false
}

/** Whether the version at `root` is the one Codex runs of its plugin, as Codex picks it
 *  (`active_plugin_version`): `local` where that is installed, else the greatest version. */
async function isActiveVersion(root: string): Promise<boolean> {
  const version = basename(root)
  const versions = (await readdir(dirname(root), { withFileTypes: true }))
    .filter((entry) => entry.isDirectory() && VERSION_NAME.test(entry.name))
    .map((entry) => entry.name)
  if (versions.includes("local")) return version === "local"
  return !versions.some((other) => other !== version && compareVersions(other, version) > 0)
}

/** Codex's order of two versions (`compare_plugin_versions`): by semver where both parse, which
 *  puts 10.4.0 after 6.10.0, else by text. Codex's semver also orders build metadata, which
 *  `Bun.semver.order` does not: two versions that differ only there compare equal here, and
 *  `isActiveVersion` keeps both rather than guess which one Codex runs. */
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

/** Gives back the write bits `bits` (the owner's by default) on `directory` and each directory
 *  under it. */
async function unseal(directory: string, bits = 0o200): Promise<void> {
  const stats = await lstat(directory)
  if (!stats.isDirectory()) return
  if ((stats.mode & bits) !== bits) await chmod(directory, (stats.mode & 0o7777) | bits)
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    if (entry.isDirectory()) await unseal(join(directory, entry.name), bits)
  }
}

async function removeTree(directory: string): Promise<boolean> {
  const stats = await lstatOrNone(directory)
  if (!stats?.isDirectory() || !(await treeOnDevice(directory, stats.dev))) return false
  await unseal(directory)
  await rm(directory, { recursive: true, force: true })
  return true
}

async function lstatOrNone(path: string): Promise<BigIntStats | undefined> {
  try {
    return await lstat(path, { bigint: true })
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT") || hasErrnoCode(error, "ENOTDIR")) return undefined
    throw error
  }
}

/** A cache entry, not a checkout, a relative path, or a path through a linked cache entry. */
async function safeInstallPath(root: string): Promise<boolean> {
  if (!isAbsolute(root) || resolve(root) !== root || !VERSION_NAME.test(basename(root)))
    return false
  if (codexPluginDataDirectory(root) === undefined) return false
  const plugin = dirname(root)
  if (basename(plugin) !== "codex-envoy") return false
  const marketplace = dirname(plugin)
  const cache = dirname(marketplace)
  const parent = await lstatOrNone(plugin)
  const version = await lstatOrNone(root)
  if (parent !== undefined && version !== undefined && parent.dev !== version.dev) return false
  for (const directory of [cache, marketplace, plugin, root]) {
    const stats = await lstatOrNone(directory)
    if (stats !== undefined && !stats.isDirectory()) return false
  }
  return true
}

/** Never chmod or recursively remove a mounted filesystem inside an installed version. */
async function treeOnDevice(directory: string, device: bigint): Promise<boolean> {
  const stats = await lstat(directory, { bigint: true })
  if (!stats.isDirectory()) return true
  if (stats.dev !== device) return false
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    if (entry.isDirectory() && !(await treeOnDevice(join(directory, entry.name), device)))
      return false
  }
  return true
}

function directoryIdentity(stats: BigIntStats): DirectoryIdentity {
  return {
    device: String(stats.dev),
    inode: String(stats.ino),
    birthtime: stats.birthtimeNs > 0n ? String(stats.birthtimeNs) : null,
  }
}

function identitiesOf(hold: VersionHold): DirectoryIdentity[] {
  return [
    { device: hold.device, inode: hold.inode, birthtime: hold.birthtime },
    ...(hold.copies ?? []),
  ]
}

function sameIdentity(left: DirectoryIdentity, right: DirectoryIdentity): boolean {
  return (
    left.device === right.device && left.inode === right.inode && left.birthtime === right.birthtime
  )
}

async function matchesHeldDirectory(
  path: string,
  group: readonly HoldFile[],
  requireBirthtime = false,
): Promise<boolean> {
  const stats = await lstat(path, { bigint: true }).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT") || hasErrnoCode(error, "ENOTDIR")) return undefined
    throw error
  })
  if (!stats?.isDirectory()) return false
  const identity = directoryIdentity(stats)
  // A directory without a birth time can be released, but not automatically deleted.
  if (requireBirthtime && identity.birthtime === null) return false
  return group.some(({ hold }) => identitiesOf(hold).some((held) => sameIdentity(held, identity)))
}

/** A stale snapshot must never unlink a fresh hold published at the same pid/version filename. */
async function removeHold(entry: HoldFile): Promise<void> {
  const current = await readFile(entry.file, "utf8").catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  })
  if (current === entry.text) await rm(entry.file, { force: true })
}

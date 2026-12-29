import { readdirSync, readFileSync, renameSync } from "node:fs"
import { mkdir, readdir, rename, rm, stat, utimes, writeFile } from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { configuredValue } from "./claude-session"

export async function writeAtomicStateFile(file: string, contents: string): Promise<void> {
  await mkdir(dirname(file), { recursive: true, mode: 0o700 })
  const temporary = `${file}.${process.pid}.${crypto.randomUUID()}.tmp`
  await writeFile(temporary, contents, { mode: 0o600 })
  await rename(temporary, file)
}

/**
 * Write `contents` beside `file`, then run `use`. The `place` it gets puts them at `file` without
 * giving up the thread, so it can run inside a database transaction. A copy that `use` does not
 * place is removed, and a removal that fails is ignored, because it would hide the error of `use`.
 * After a placed copy nothing more is awaited, so the caller can act before a turn of the event loop.
 */
export async function withStagedStateFile(
  file: string,
  contents: string,
  use: (place: () => undefined) => void | Promise<void>,
): Promise<void> {
  await mkdir(dirname(file), { recursive: true, mode: 0o700 })
  const temporary = `${file}.${process.pid}.${crypto.randomUUID()}.tmp`
  let placed = false
  try {
    await writeFile(temporary, contents, { mode: 0o600 })
    await use(() => {
      renameSync(temporary, file)
      placed = true
    })
  } finally {
    if (!placed) await rm(temporary, { force: true }).catch(() => undefined)
  }
}

export async function touchStateFile(file: string): Promise<void> {
  const now = new Date()
  await utimes(file, now, now)
}

export type StaleStateEntry = (file: string) => boolean | Promise<boolean>

export async function pruneStateDirectory(
  directory: string,
  isStale: StaleStateEntry,
): Promise<void> {
  const entries = await readdir(directory).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  for (const entry of entries) {
    const file = join(directory, entry)
    if (!(await isStale(file))) continue
    await rm(file, { recursive: true, force: true })
  }
}

export const STATE_FILE_MAX_AGE_MS = 30 * 24 * 60 * 60 * 1_000

export async function writtenLongAgo(file: string): Promise<boolean> {
  const modified = await stat(file).then(
    (stats) => stats.mtimeMs,
    () => undefined,
  )
  return modified !== undefined && Date.now() - modified > STATE_FILE_MAX_AGE_MS
}

const TITLES_DIRECTORY = "titles"

export function sessionTitleFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, TITLES_DIRECTORY, `${encodeURIComponent(sessionId)}.txt`)
}

export async function writeChosenTitle(file: string, title: string): Promise<void> {
  await writeAtomicStateFile(file, `${title}\n`)
}

export async function removeChosenTitle(file: string): Promise<void> {
  await rm(file, { force: true })
}

export function readChosenTitleSync(file: string): string | undefined {
  try {
    return readFileSync(file, "utf8")
  } catch {
    return undefined
  }
}

export async function recordChosenTitle(
  sessionId: string,
  title: string | undefined,
): Promise<void> {
  const pluginData = configuredValue(process.env["CLAUDE_PLUGIN_DATA"])
  if (pluginData === undefined) return
  const file = sessionTitleFile(pluginData, sessionId)
  const chosen = configuredValue(title)
  if (chosen === undefined) await removeChosenTitle(file)
  else await writeChosenTitle(file, chosen)
}

export async function pruneStaleSessionTitles(stateDirectory: string): Promise<void> {
  await pruneStateDirectory(join(stateDirectory, TITLES_DIRECTORY), writtenLongAgo)
}

const NOTICES_DIRECTORY = "notices"

export function sessionNoticeFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, NOTICES_DIRECTORY, `${encodeURIComponent(sessionId)}.txt`)
}

export async function writeSessionNotice(file: string, text: string): Promise<void> {
  await writeAtomicStateFile(file, text)
}

export function readSessionNoticeSync(file: string): string | undefined {
  try {
    const content = readFileSync(file, "utf8")
    return content.length > 0 ? content : undefined
  } catch {
    return undefined
  }
}

export async function removeSessionNotice(file: string): Promise<void> {
  await rm(file, { force: true })
}

const RETRY_SUFFIX = ".retry"
const CLAIMED_SUFFIX = ".claimed"

function uniqueSuffix(): string {
  return `${process.pid}.${crypto.randomUUID()}`
}

/**
 * Find retry files for a session's notice file. Retry files are prior deliveries
 * whose stdout write failed. They live beside the original file with a `.retry`
 * suffix and a unique discriminator. Returns full paths sorted oldest first
 * (lexicographic by name, which embeds the UUID, so not strictly temporal — but
 * ordering only affects which failed delivery is retried first, not correctness).
 */
function pendingRetryFiles(file: string): string[] {
  const dir = dirname(file)
  const prefix = basename(file)
  try {
    return readdirSync(dir)
      .filter((entry) => entry.startsWith(prefix) && entry.endsWith(RETRY_SUFFIX))
      .sort()
      .map((entry) => join(dir, entry))
  } catch {
    return []
  }
}

/**
 * Atomically claim a pending notice file by renaming it. Checks retry files
 * first (prior deliveries whose stdout write failed), then the original.
 * Returns the claimed file path, its text, and the original path, or `undefined`
 * when nothing is pending. The caller outputs the text, then removes the claimed
 * file. A new outage episode can safely write to the original path while the
 * claimed file exists at a different path. Each claim path is unique even within
 * one process and one millisecond.
 */
export function claimSessionNotice(
  file: string,
): { readonly claimed: string; readonly text: string; readonly original: string } | undefined {
  const sources = [...pendingRetryFiles(file), file]
  for (const source of sources) {
    const claimed = `${file}.${uniqueSuffix()}${CLAIMED_SUFFIX}`
    try {
      renameSync(source, claimed)
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue
      throw error
    }
    try {
      const content = readFileSync(claimed, "utf8")
      if (content.length === 0) {
        rm(claimed, { force: true }).catch(() => {})
        continue
      }
      return { claimed, text: content, original: file }
    } catch {
      // Read failed after a successful claim — park at a unique retry path so
      // the next prompt picks it up without clobbering other retry files.
      try {
        renameSync(claimed, `${file}.${uniqueSuffix()}${RETRY_SUFFIX}`)
      } catch {
        // Both the read and the recovery rename failed. Leave the claimed file
        // for pruneStaleSessionNotices to clean up eventually.
      }
      return undefined
    }
  }
  return undefined
}

/**
 * After a successful claim, if the stdout write fails, park the claimed file at
 * a unique retry path so the next prompt picks it up. Each call creates a
 * distinct retry file — multiple failed deliveries do not clobber each other.
 */
export function releaseSessionNotice(claimed: string, original: string): void {
  try {
    renameSync(claimed, `${original}.${uniqueSuffix()}${RETRY_SUFFIX}`)
  } catch {
    // If the rename fails, leave the claimed file for pruning.
  }
}

export async function pruneStaleSessionNotices(stateDirectory: string): Promise<void> {
  await pruneStateDirectory(join(stateDirectory, NOTICES_DIRECTORY), writtenLongAgo)
}

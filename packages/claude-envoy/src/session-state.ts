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

const PENDING_SUFFIX = ".pending"
const RETRY_SUFFIX = ".retry"
const CLAIMED_SUFFIX = ".claimed"

function uniqueSuffix(): string {
  return `${process.pid}.${crypto.randomUUID()}`
}

export async function writeSessionNotice(file: string, text: string): Promise<void> {
  await writeAtomicStateFile(`${file}.${uniqueSuffix()}${PENDING_SUFFIX}`, text)
}

export function readSessionNoticeSync(file: string): string | undefined {
  // Check the original path first (backward compat with older single-file writes).
  try {
    const content = readFileSync(file, "utf8")
    if (content.length > 0) return content
  } catch {
    // fall through
  }
  // Scan for pending or retry files written by the multi-file writer.
  const dir = dirname(file)
  const prefix = basename(file)
  try {
    const entries = readdirSync(dir).filter(
      (entry) =>
        entry.startsWith(prefix) &&
        (entry.endsWith(PENDING_SUFFIX) || entry.endsWith(RETRY_SUFFIX)),
    )
    for (const entry of entries.sort()) {
      try {
        const content = readFileSync(join(dir, entry), "utf8")
        if (content.length > 0) return content
      } catch {
        continue
      }
    }
  } catch {
    // directory does not exist
  }
  return undefined
}

export async function removeSessionNotice(file: string): Promise<void> {
  await rm(file, { force: true })
}

/**
 * Find unclaimed notice files for a session: retry files (prior failed
 * deliveries) first, then pending files (episodes not yet attempted), sorted
 * lexicographically within each group. Returns full paths.
 */
function pendingNoticeFiles(file: string): string[] {
  const dir = dirname(file)
  const prefix = basename(file)
  try {
    const entries = readdirSync(dir).filter((entry) => entry.startsWith(prefix))
    const retries = entries.filter((e) => e.endsWith(RETRY_SUFFIX)).sort()
    const pending = entries.filter((e) => e.endsWith(PENDING_SUFFIX)).sort()
    return [...retries, ...pending].map((entry) => join(dir, entry))
  } catch {
    return []
  }
}

/**
 * Atomically claim one pending notice file by renaming it. Checks retry files
 * first (prior failed deliveries), then pending files (undelivered episodes),
 * then the original path (backward compatibility with older single-file writes).
 * Returns the claimed path, its text, and the original path, or `undefined`
 * when nothing is pending. Each claim path is unique.
 */
export function claimSessionNotice(
  file: string,
): { readonly claimed: string; readonly text: string; readonly original: string } | undefined {
  const sources = [...pendingNoticeFiles(file), file]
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
      try {
        renameSync(claimed, `${file}.${uniqueSuffix()}${RETRY_SUFFIX}`)
      } catch {
        // Leave the claimed file for pruneStaleSessionNotices.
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

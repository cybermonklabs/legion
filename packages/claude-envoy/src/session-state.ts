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

const NOTICE_SEP = "="

function uniqueSuffix(): string {
  return `${process.pid}.${crypto.randomUUID()}`
}

export async function writeSessionNotice(file: string, text: string): Promise<void> {
  await writeAtomicStateFile(`${file}${NOTICE_SEP}${uniqueSuffix()}${PENDING_SUFFIX}`, text)
}

export function readSessionNoticeSync(file: string): string | undefined {
  try {
    const content = readFileSync(file, "utf8")
    if (content.length > 0) return content
  } catch {}
  const dir = dirname(file)
  const ownPrefix = `${basename(file)}${NOTICE_SEP}`
  try {
    const entries = readdirSync(dir).filter(
      (entry) =>
        entry.startsWith(ownPrefix) &&
        (entry.endsWith(PENDING_SUFFIX) || entry.endsWith(RETRY_SUFFIX)),
    )
    for (const entry of entries.sort()) {
      try {
        const content = readFileSync(join(dir, entry), "utf8")
        if (content.length > 0) return content
      } catch {}
    }
  } catch {}
  return undefined
}

export async function removeSessionNotice(file: string): Promise<void> {
  await rm(file, { force: true })
}

function pendingNoticeFiles(file: string): string[] {
  const dir = dirname(file)
  const ownPrefix = `${basename(file)}${NOTICE_SEP}`
  try {
    const entries = readdirSync(dir).filter((entry) => entry.startsWith(ownPrefix))
    const retries = entries.filter((e) => e.endsWith(RETRY_SUFFIX)).sort()
    const pending = entries.filter((e) => e.endsWith(PENDING_SUFFIX)).sort()
    return [...retries, ...pending].map((entry) => join(dir, entry))
  } catch {
    return []
  }
}

export function claimSessionNotice(
  file: string,
): { readonly claimed: string; readonly text: string; readonly original: string } | undefined {
  const sources = [...pendingNoticeFiles(file), file]
  for (const source of sources) {
    const claimed = `${file}${NOTICE_SEP}${uniqueSuffix()}${CLAIMED_SUFFIX}`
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
        renameSync(claimed, `${file}${NOTICE_SEP}${uniqueSuffix()}${RETRY_SUFFIX}`)
      } catch {}
      return undefined
    }
  }
  return undefined
}

export function releaseSessionNotice(claimed: string, original: string): void {
  try {
    renameSync(claimed, `${original}${NOTICE_SEP}${uniqueSuffix()}${RETRY_SUFFIX}`)
  } catch {}
}

export async function pruneStaleSessionNotices(stateDirectory: string): Promise<void> {
  await pruneStateDirectory(join(stateDirectory, NOTICES_DIRECTORY), writtenLongAgo)
}

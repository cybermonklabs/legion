import { readFileSync, renameSync } from "node:fs"
import { type FileHandle, mkdir, open, readdir, rename, rm, stat, utimes } from "node:fs/promises"
import { dirname, join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { configuredValue } from "./claude-session"

async function reservedStage(file: string): Promise<{ temporary: string; staged: FileHandle }> {
  await mkdir(dirname(file), { recursive: true, mode: 0o700 })
  const temporary = `${file}.${process.pid}.${crypto.randomUUID()}.tmp`
  return { temporary, staged: await open(temporary, "wx", 0o600) }
}

async function filled(staged: FileHandle, contents: string): Promise<void> {
  try {
    await staged.writeFile(contents)
  } finally {
    await staged.close()
  }
}

export async function writeAtomicStateFile(file: string, contents: string): Promise<void> {
  const { temporary, staged } = await reservedStage(file)
  try {
    await filled(staged, contents)
    await rename(temporary, file)
  } catch (error) {
    await rm(temporary, { force: true }).catch(() => undefined)
    throw error
  }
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
  const { temporary, staged } = await reservedStage(file)
  let placed = false
  try {
    await filled(staged, contents)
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

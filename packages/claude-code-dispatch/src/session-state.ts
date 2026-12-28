/**
 * Session state management for the dispatch plugin.
 * Handles chosen title storage.
 *
 * Origin: packages/claude-envoy/src/session-state.ts (title-related functions)
 * TODO(INFRA-9958): move to packages/dispatch-session once that package exists.
 */
import { readFileSync } from "node:fs"
import { mkdir, rename, rm, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"

async function writeAtomicStateFile(file: string, contents: string): Promise<void> {
  await mkdir(dirname(file), { recursive: true, mode: 0o700 })
  const temporary = `${file}.${process.pid}.${crypto.randomUUID()}.tmp`
  await writeFile(temporary, contents, { mode: 0o600 })
  await rename(temporary, file)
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

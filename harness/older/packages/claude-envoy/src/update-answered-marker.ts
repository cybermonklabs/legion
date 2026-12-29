import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { writeAtomicStateFile } from "./session-state"

export const UPDATE_ANSWERED_MARKER = "update-answered"

export function markUpdateAnswered(dir: string): void {
  mkdirSync(dir, { recursive: true, mode: 0o700 })
  writeFileSync(join(dir, UPDATE_ANSWERED_MARKER), `${new Date().toISOString()}\n`, { mode: 0o600 })
}

export async function markVersionedUpdateAnswered(dir: string): Promise<void> {
  await writeAtomicStateFile(join(dir, UPDATE_ANSWERED_MARKER), `${crypto.randomUUID()}\n`)
}

export function readUpdateAnsweredMark(dir: string): string | undefined {
  try {
    return readFileSync(join(dir, UPDATE_ANSWERED_MARKER), "utf8")
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
}

export function updateAnsweredMarked(dir: string): boolean {
  return existsSync(join(dir, UPDATE_ANSWERED_MARKER))
}

export function clearUpdateAnswered(dir: string): void {
  rmSync(join(dir, UPDATE_ANSWERED_MARKER), { force: true })
}

import { existsSync, mkdirSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"

export const UPDATE_ANSWERED_MARKER = "update-answered"

export function markUpdateAnswered(dir: string): void {
  mkdirSync(dir, { recursive: true, mode: 0o700 })
  writeFileSync(join(dir, UPDATE_ANSWERED_MARKER), `${new Date().toISOString()}\n`, { mode: 0o600 })
}

export function updateAnsweredMarked(dir: string): boolean {
  return existsSync(join(dir, UPDATE_ANSWERED_MARKER))
}

export function clearUpdateAnswered(dir: string): void {
  rmSync(join(dir, UPDATE_ANSWERED_MARKER), { force: true })
}

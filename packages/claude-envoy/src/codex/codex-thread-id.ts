import { lstatSync } from "node:fs"
import { join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"

export function threadIdShape(id: string): boolean {
  return /^[0-9A-Za-z-]+$/.test(id)
}

export function codexHostRecordsFile(stateDirectory: string, sessionId: string): string {
  if (!threadIdShape(sessionId)) throw new Error("Codex host records require a valid thread id")
  return join(stateDirectory, "codex-host-records", `${sessionId}.jsonl`)
}

function pathPresent(path: string, nonEmptyOnly = false): boolean {
  try {
    const info = lstatSync(path)
    return nonEmptyOnly ? info.size > 0 : true
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    // An unreadable path cannot be treated as absent.
    return true
  }
}

export function hasCodexHostRecords(stateDirectory: string, sessionId: string): boolean {
  if (!threadIdShape(sessionId)) return false
  const file = codexHostRecordsFile(stateDirectory, sessionId)
  return pathPresent(file) || pathPresent(`${file}.lock`, true)
}

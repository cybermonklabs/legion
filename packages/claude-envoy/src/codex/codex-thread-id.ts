import { join } from "node:path"

export function threadIdShape(id: string): boolean {
  return /^[0-9A-Za-z-]+$/.test(id)
}

export function codexHostRecordsFile(stateDirectory: string, sessionId: string): string {
  if (!threadIdShape(sessionId)) throw new Error("Codex host records require a valid thread id")
  return join(stateDirectory, "codex-host-records", `${sessionId}.jsonl`)
}

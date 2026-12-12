import { readFileSync } from "node:fs"
import { completeLines } from "@legion/test-fixtures/transcript-lines"

interface RolloutRow {
  type?: string
  payload?: {
    type?: string
    role?: string
    content?: { text?: string }[]
  }
}

/** Rollout rows, each complete line of the thread's transcript. Codex appends to the transcript
 *  while a fixture polls it, so a last line with no newline yet is left for the next read. */
export function rolloutRows(path: string): RolloutRow[] {
  return completeLines(readFileSync(path, "utf8")).map((line) => JSON.parse(line))
}

// The readers a Codex fixture polls while a live host appends to the file they read: the thread's
// transcript and the admission hook's decisions. Each parses only complete lines, so a read that
// comes between a row's bytes and its newline answers "not yet" rather than throwing.

import { existsSync, readFileSync } from "node:fs"
import { completeLines } from "@legion/test-fixtures/transcript-lines"

interface RolloutRow {
  type?: string
  payload?: {
    type?: string
    role?: string
    content?: { text?: string }[]
  }
}

/** One run of the admission hook, as the fixture's wrapper around the shipped hook records it:
 *  whether the prompt carried a Dispatch message's marker, whether the hook blocked it, and the
 *  session it ran for. */
export interface AdmissionDecision {
  marked: boolean
  blocked: boolean
  session?: string
}

/** Rollout rows, each complete line of the thread's transcript. Codex appends to the transcript
 *  while a fixture polls it, so a last line with no newline yet is left for the next read. */
export function rolloutRows(path: string): RolloutRow[] {
  return completeLines(readFileSync(path, "utf8")).map((line) => JSON.parse(line))
}

/** How many turns the thread's transcript records as complete. */
export function completedTurns(path: string): number {
  return rolloutRows(path).filter((row) => row.payload?.type === "task_complete").length
}

/** How many user rows of the thread's transcript hold a text that starts with `prefix`: the
 *  copies of one prompt the host handed the model. */
export function userCopies(path: string, prefix: string): number {
  return rolloutRows(path).filter(
    (row) =>
      row.type === "response_item" &&
      row.payload?.role === "user" &&
      row.payload.content?.some((part) => part.text?.startsWith(prefix)),
  ).length
}

/** Each complete line of the admission hook's decisions file; none before the hook first runs and
 *  creates it. The hook appends while a fixture polls, as Codex does to the transcript. */
export function admissionDecisions(path: string): AdmissionDecision[] {
  return existsSync(path)
    ? completeLines(readFileSync(path, "utf8")).map((line) => JSON.parse(line))
    : []
}

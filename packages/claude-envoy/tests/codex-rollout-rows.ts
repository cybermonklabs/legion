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

export interface AdmissionDecision {
  marked: boolean
  blocked: boolean
  session?: string
}

export function rolloutRows(path: string): RolloutRow[] {
  return completeLines(readFileSync(path, "utf8")).map((line) => JSON.parse(line))
}

export function completedTurns(path: string): number {
  return rolloutRows(path).filter((row) => row.payload?.type === "task_complete").length
}

export function userCopies(path: string, prefix: string): number {
  return rolloutRows(path).filter(
    (row) =>
      row.type === "response_item" &&
      row.payload?.role === "user" &&
      row.payload.content?.some((part) => part.text?.startsWith(prefix)),
  ).length
}

export function admissionDecisions(path: string): AdmissionDecision[] {
  return existsSync(path)
    ? completeLines(readFileSync(path, "utf8")).map((line) => JSON.parse(line))
    : []
}

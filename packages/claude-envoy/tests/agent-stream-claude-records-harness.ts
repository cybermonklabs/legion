import { readFile } from "node:fs/promises"
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamPart,
  type AgentStreamReplay,
  type AgentStreamToolResult,
} from "@legion/contracts"
import { type Running, SESSION } from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"

export type Row = Record<string, unknown>

export const PROJECT = "-work-project"

export async function recordedRows(path: string): Promise<Row[]> {
  const text = await readFile(path, "utf8")
  return text
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line) as Row)
}

export const jsonl = (rows: readonly Row[]): string =>
  rows.map((row) => `${JSON.stringify(row)}\n`).join("")

export function blocks(row: Row): Row[] {
  const content = (row["message"] as Row | undefined)?.["content"]
  return Array.isArray(content) ? (content as Row[]) : []
}

export const finalResponse = (row: Row) =>
  row["type"] === "assistant" && (row["message"] as Row | undefined)?.["stop_reason"] === "end_turn"

export async function replayNaming(
  live: Running,
  reply: string,
  session: string,
): Promise<AgentStreamReplay> {
  await live.control(
    session,
    { frames: ["plan", "subagents"], type: "replay", v: AGENT_STREAM_PROTOCOL },
    reply,
  )
  await waitFor(async () => live.answered(reply) !== undefined, `the replay on ${reply}`)
  return live.answered(reply) as AgentStreamReplay
}

export function toolResults(
  frames: readonly AgentStreamFrame[],
): Map<string, AgentStreamToolResult> {
  return new Map(
    frames.flatMap((frame) =>
      frame.kind === "tool-result" ? [[frame.result.toolCallId, frame.result] as const] : [],
    ),
  )
}

export function toolCalls(
  frames: readonly AgentStreamFrame[],
): Map<string, Extract<AgentStreamPart, { type: "tool-call" }>> {
  return new Map(
    frames.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) =>
            part.type === "tool-call" ? [[part.toolCallId, part] as const] : [],
          )
        : [],
    ),
  )
}

export function chainRow(
  uuid: string,
  parentUuid: string | null,
  offset: number,
  fields: Row,
): Row {
  return {
    isSidechain: false,
    parentUuid,
    sessionId: SESSION,
    timestamp: new Date(Date.parse("2026-12-18T09:00:00.000Z") + offset).toISOString(),
    uuid,
    ...fields,
  }
}

export const BACKGROUND_CALL = "toolu_background"
export const BACKGROUND_AGENT = "a0123456789abcdef"

export function backgroundChildRow(offset: number, uuid: string, fields: Row): Row {
  return {
    agentId: BACKGROUND_AGENT,
    isSidechain: true,
    sessionId: SESSION,
    timestamp: new Date(Date.parse("2026-12-18T09:00:00.000Z") + offset).toISOString(),
    uuid,
    ...fields,
  }
}

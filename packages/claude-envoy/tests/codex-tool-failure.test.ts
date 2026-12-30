import { describe, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import { transcriptReader } from "../src/codex/codex-transcript"

function recorded(name: string): string[] {
  return readFileSync(join(import.meta.dir, "fixtures", "codex", name), "utf8")
    .trimEnd()
    .split("\n")
}

function outputLine(callId: string, kind: string, output: unknown): string {
  return JSON.stringify({
    ordinal: 2,
    payload: { call_id: callId, output, type: kind },
    timestamp: "2026-12-28T21:29:21.452Z",
    type: "response_item",
  })
}

function callLine(callId: string, kind: string, name: string, namespace?: string): string {
  return JSON.stringify({
    ordinal: 1,
    payload: {
      call_id: callId,
      name,
      type: kind,
      ...(namespace === undefined ? {} : { namespace }),
    },
    timestamp: "2026-12-28T21:29:21.400Z",
    type: "response_item",
  })
}

const EXEC_CALL = callLine("exec_1", "custom_tool_call", "exec")

function itemLine(item: object): string {
  return JSON.stringify({
    ordinal: 3,
    payload: { item, type: "item_completed" },
    timestamp: "2026-12-28T21:29:21.452Z",
    type: "event_msg",
  })
}

function codeModeOutput(status: string, ...texts: string[]): unknown[] {
  return [
    { text: `${status}\nWall time 0.2 seconds\nOutput:\n`, type: "input_text" },
    ...texts.map((text) => ({ text, type: "input_text" })),
  ]
}

function failedCalls(...lines: string[]): string[] {
  const read = transcriptReader()
  return lines.flatMap((line) =>
    read(line).flatMap((event) => (event.kind === "tool-failed" ? [event.callId] : [])),
  )
}

describe("a Codex call the rollout records as failed", () => {
  test("a command or MCP call whose completed item says failed is a failed call, and one that completed is not", () => {
    expect(failedCalls(...recorded("failed-calls-0.174.0.jsonl"))).toEqual([
      "shell_fail",
      "shell_missing",
      "mcp_fail",
    ])
  })

  test("a command whose item Codex writes after the call's result is a failed call", () => {
    expect(failedCalls(...recorded("late-failures-0.174.0.jsonl"))).toEqual([
      "outlives_first_result",
      "child_holds_output_0",
    ])
  })

  test("a command whose item says declined is a failed call", () => {
    const line = itemLine({ id: "call_1", status: "declined", type: "CommandExecution" })
    expect(failedCalls(line)).toEqual(["call_1"])
  })

  test.each([
    [
      "a command still in progress",
      { id: "call_1", status: "in_progress", type: "CommandExecution" },
    ],
    ["an MCP call still in progress", { id: "call_1", status: "inProgress", type: "McpToolCall" }],
    ["an MCP call that completed", { id: "call_1", status: "completed", type: "McpToolCall" }],
    ["a failed command with no id", { status: "failed", type: "CommandExecution" }],
  ])("%s is not a failed call", (_case, item) => {
    expect(failedCalls(itemLine(item))).toEqual([])
  })

  test("the failure comes before the call's result on the line that holds both", () => {
    const read = transcriptReader()
    read(EXEC_CALL)
    const line = outputLine("exec_1", "custom_tool_call_output", codeModeOutput("Script failed"))
    expect(read(line).map((event) => event.kind)).toEqual(["tool-failed", "tool-result"])
  })

  test("a code-mode exec whose script failed is a failed call", () => {
    const line = outputLine(
      "exec_1",
      "custom_tool_call_output",
      codeModeOutput("Script failed", "Script error:\nReferenceError: missing is not defined"),
    )
    expect(failedCalls(EXEC_CALL, line)).toEqual(["exec_1"])
  })

  test.each([
    ["no namespace", undefined],
    ["the default namespace", "functions"],
  ])(
    "a wait on a cell whose script failed, called with %s, is a failed call",
    (_case, namespace) => {
      const call = callLine("wait_1", "function_call", "wait", namespace)
      const line = outputLine("wait_1", "function_call_output", codeModeOutput("Script failed"))
      expect(failedCalls(call, line)).toEqual(["wait_1"])
    },
  )

  test.each([
    ["completed", codeModeOutput("Script completed", "Script failed\nWall time 0.1 seconds")],
    ["terminated, which Codex counts as a success", codeModeOutput("Script terminated")],
    ["is still running", codeModeOutput("Script running with cell ID 7")],
  ])("a code-mode exec whose script %s is not a failed call", (_case, output) => {
    const line = outputLine("exec_1", "custom_tool_call_output", output)
    expect(failedCalls(EXEC_CALL, line)).toEqual([])
  })

  test("a result in plain text that opens with a script's failure is not a failed call", () => {
    const line = outputLine(
      "exec_1",
      "custom_tool_call_output",
      "Script failed\nWall time 0.1 seconds",
    )
    expect(failedCalls(EXEC_CALL, line)).toEqual([])
  })

  test("a failed script whose header gives the code-mode share of the wall time is a failed call", () => {
    const header =
      "Script failed\nWall time 1.250 seconds (code-mode 0.750 seconds; overhead 0.500 seconds)\nOutput:\n"
    const line = outputLine("exec_1", "custom_tool_call_output", [
      { text: header, type: "input_text" },
    ])
    expect(failedCalls(EXEC_CALL, line)).toEqual(["exec_1"])
  })

  test("an exec result whose first text is not a status header is not a failed call", () => {
    const line = outputLine("exec_1", "custom_tool_call_output", [
      { text: "Script failed\nThis is a report about an earlier script.", type: "input_text" },
    ])
    expect(failedCalls(EXEC_CALL, line)).toEqual([])
  })

  test("a dynamic tool's result that opens like a failed script is not a failed call, when the call succeeded or failed and when the tool is named wait", () => {
    expect(failedCalls(...recorded("dynamic-script-text-0.174.0.jsonl"))).toEqual([])
  })

  test("a wait whose call id names an item of another tool is not a code-mode wait", () => {
    const call = callLine("wait_1", "function_call", "wait")
    const item = itemLine({ id: "wait_1", status: "completed", type: "CollabAgentToolCall" })
    const line = outputLine("wait_1", "function_call_output", codeModeOutput("Script failed"))
    expect(failedCalls(call, item, line)).toEqual([])
  })

  test.each([
    ["a function call named exec", callLine("call_1", "function_call", "exec")],
    ["a custom call named wait", callLine("call_1", "custom_tool_call", "wait")],
    ["a wait in another namespace", callLine("call_1", "function_call", "wait", "mcp__tools")],
    ["no call the reader saw", undefined],
  ])(
    "a result that opens like a failed script, answering %s, is not a failed call",
    (_case, call) => {
      const line = outputLine("call_1", "function_call_output", codeModeOutput("Script failed"))
      expect(failedCalls(...(call === undefined ? [] : [call]), line)).toEqual([])
    },
  )
})

// Claude Code runs this hook after each tool call (PostToolUse) and each failed one
// (PostToolUseFailure), from hooks/hooks.json. In a Lattice pod it asks the launcher to save the
// workspace and gives the model the launcher's answer as hook context. Oh My Pi's tool_result
// handler does the same in pi-legion (latticeSaveLine in packages/pi-legion/extensions/legion.ts):
// the same tools ask, the wait is the same 2 s, and the words are the same. The hook exits 0 in
// all cases, so it never stops the tool's result.

import { resolve } from "node:path"

const READ_ONLY_TOOLS: Readonly<Record<string, true>> = {
  Read: true,
  Glob: true,
  Grep: true,
  LS: true,
}
const SAVE_WAIT_MS = 2_000
const UNSPECIFIED = "Not covered: workspace changes since the last confirmed save, /legion/scratch."

type ToolEvent = "PostToolUse" | "PostToolUseFailure"

interface ToolCall {
  readonly event: ToolEvent
  readonly tool: string | undefined
  readonly cwd: string
  // The path the tool wrote, from its input, resolved against cwd: the launcher reports the working
  // copy that holds it, so a tool that edits another checkout by path gets that checkout's receipt.
  readonly path: string | undefined
}

// An input that does not parse names no tool, so the hook asks for a save: only a tool known to
// be read-only goes without one. Claude Code runs the hook in the session's directory.
function toolCall(text: string): ToolCall {
  let input: unknown
  try {
    input = JSON.parse(text)
  } catch {
    input = undefined
  }
  const fields =
    typeof input === "object" && input !== null ? (input as Record<string, unknown>) : {}
  const { hook_event_name: event, tool_name: tool, cwd, tool_input: toolInput } = fields
  const directory = typeof cwd === "string" && cwd !== "" ? cwd : process.cwd()
  const toolArguments =
    typeof toolInput === "object" && toolInput !== null
      ? (toolInput as Record<string, unknown>)
      : {}
  const written = [
    toolArguments["file_path"],
    toolArguments["notebook_path"],
    toolArguments["path"],
  ].find((value): value is string => typeof value === "string" && value !== "")
  return {
    event: event === "PostToolUseFailure" ? "PostToolUseFailure" : "PostToolUse",
    tool: typeof tool === "string" ? tool : undefined,
    cwd: directory,
    path: written === undefined ? undefined : resolve(directory, written),
  }
}

// A line the hook makes without the launcher's receipt names the tool's working directory; it
// covers nothing there.
function localLine(cwd: string, reason: string): string {
  return `Lattice save of ${cwd}: local (${reason}). ${UNSPECIFIED}`
}

function receiptLine(cwd: string, report: unknown): string {
  if (
    report !== null &&
    typeof report === "object" &&
    "workingCopy" in report &&
    typeof report.workingCopy === "string" &&
    report.workingCopy !== "" &&
    "state" in report &&
    (report.state === "local" || report.state === "stored" || report.state === "recorded") &&
    "notCovered" in report &&
    Array.isArray(report.notCovered) &&
    report.notCovered.every((entry: unknown) => typeof entry === "string")
  ) {
    const reason =
      "reason" in report && typeof report.reason === "string" ? ` (${report.reason})` : ""
    const uncovered =
      report.notCovered.length > 0 ? ` Not covered: ${report.notCovered.join(", ")}.` : ""
    return `Lattice save of ${report.workingCopy}: ${report.state}${reason}.${uncovered}`
  }
  return localLine(cwd, "launcher returned an invalid save result")
}

async function askLauncher(socket: string, call: ToolCall, signal: AbortSignal): Promise<string> {
  try {
    const response = await fetch("http://localhost/save", {
      unix: socket,
      method: "POST",
      body: JSON.stringify({ cwd: call.cwd, path: call.path }),
      signal,
      redirect: "error",
    })
    if (!response.ok) return localLine(call.cwd, "launcher refused the save request")
    return receiptLine(call.cwd, await response.json())
  } catch {
    return localLine(call.cwd, signal.aborted ? "2 s wait expired" : "launcher save request failed")
  }
}

// The race ends the wait at 2 s even where a stage of the request does not see the abort.
async function saveLine(call: ToolCall): Promise<string> {
  const socket = process.env["LEGION_LATTICE_SAVE_SOCKET"]
  if (!socket) return localLine(call.cwd, "launcher save socket unavailable")
  const signal = AbortSignal.timeout(SAVE_WAIT_MS)
  const expired = Promise.withResolvers<string>()
  signal.addEventListener("abort", () => expired.resolve(localLine(call.cwd, "2 s wait expired")), {
    once: true,
  })
  return Promise.race([askLauncher(socket, call, signal), expired.promise])
}

async function main(): Promise<void> {
  let text = ""
  try {
    // Read the input to its end in all cases, so that Claude Code's write to the hook ends.
    text = await Bun.stdin.text()
  } catch {}
  if (!process.env["LEGION_LATTICE_WORKSPACE"]) return
  let event: ToolEvent = "PostToolUse"
  let line: string
  let cwd = process.cwd()
  try {
    const call = toolCall(text)
    event = call.event
    cwd = call.cwd
    if (call.tool !== undefined && Object.hasOwn(READ_ONLY_TOOLS, call.tool)) return
    line = await saveLine(call)
  } catch {
    line = localLine(cwd, "launcher save request failed")
  }
  const output = { hookSpecificOutput: { hookEventName: event, additionalContext: line } }
  await Bun.write(Bun.stdout, `${JSON.stringify(output)}\n`)
}

try {
  await main()
} catch {}
process.exit(0)

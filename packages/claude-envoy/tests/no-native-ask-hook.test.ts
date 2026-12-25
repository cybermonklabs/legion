import { expect, test } from "bun:test"
import { mkdtemp, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const packageRoot = resolve(import.meta.dir, "..")
const hookEntry = join(packageRoot, "hooks", "session-hook.ts")
const askCall = {
  session_id: "s-1",
  hook_event_name: "PreToolUse",
  tool_name: "AskUserQuestion",
  tool_input: { questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }] },
}
const withDispatch = { DISPATCH_URL: "http://127.0.0.1:9", DISPATCH_TOKEN: fixtureSecret("dsp") }

async function runHook(
  env: Record<string, string>,
  input: Record<string, unknown>,
): Promise<{ readonly exitCode: number; readonly stdout: string; readonly stderr: string }> {
  const run = Bun.spawn([process.execPath, hookEntry, "no-native-ask"], {
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: new TextEncoder().encode(JSON.stringify({ cwd: env["HOME"], ...input })),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [exitCode, stdout, stderr] = await Promise.all([
    run.exited,
    new Response(run.stdout).text(),
    new Response(run.stderr).text(),
  ])
  return { exitCode, stdout, stderr }
}

test("with Dispatch on, Claude Code's AskUserQuestion is denied and the agent is sent to dispatch ask", async () => {
  const home = await mkdtemp(join(tmpdir(), "claude-envoy-no-native-ask-"))
  try {
    const result = await runHook({ HOME: home, ...withDispatch }, askCall)

    expect(result.exitCode).toBe(0)
    expect(JSON.parse(result.stdout)).toEqual({
      hookSpecificOutput: {
        hookEventName: "PreToolUse",
        permissionDecision: "deny",
        permissionDecisionReason:
          "Dispatch is on in this session, so Claude Code's AskUserQuestion is off: ask a person with `dispatch ask`.",
      },
    })
  } finally {
    await rm(home, { recursive: true, force: true })
  }
})

test("with Dispatch off, or for another tool, the hook decides nothing", async () => {
  const home = await mkdtemp(join(tmpdir(), "claude-envoy-no-native-ask-"))
  try {
    const off = await runHook({ HOME: home }, askCall)
    expect(off.exitCode).toBe(0)
    expect(off.stdout).toBe("")

    const other = await runHook({ HOME: home, ...withDispatch }, { ...askCall, tool_name: "Bash" })
    expect(other.exitCode).toBe(0)
    expect(other.stdout).toBe("")
  } finally {
    await rm(home, { recursive: true, force: true })
  }
})

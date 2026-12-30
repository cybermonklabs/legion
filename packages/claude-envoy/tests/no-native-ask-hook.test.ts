import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import hooks from "../hooks/hooks.json" with { type: "json" }
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const hookEntry = join(resolve(import.meta.dir, ".."), "hooks", "session-hook.ts")
const makeDirectory = temporaryDirectories("claude-envoy-no-native-ask")
const askCall = {
  session_id: "s-1",
  hook_event_name: "PreToolUse",
  tool_name: "AskUserQuestion",
  tool_input: { questions: [{ question: "Which?", options: [{ label: "A" }, { label: "B" }] }] },
}
const withDispatch = { DISPATCH_URL: "http://127.0.0.1:9", DISPATCH_TOKEN: fixtureSecret("dsp") }

async function runHook(
  env: Record<string, string>,
  input: Record<string, unknown> | string = askCall,
): Promise<{ readonly exitCode: number; readonly stdout: string; readonly stderr: string }> {
  const home = makeDirectory()
  const run = Bun.spawn([process.execPath, hookEntry, "no-native-ask"], {
    cwd: home,
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, HOME: home, ...env },
    stdin: new TextEncoder().encode(
      typeof input === "string" ? input : JSON.stringify({ cwd: home, ...input }),
    ),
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

test("with Dispatch on, AskUserQuestion is denied with one line that sends the agent to dispatch ask", async () => {
  const result = await runHook(withDispatch)

  expect(result.exitCode).toBe(0)
  const output = JSON.parse(result.stdout)
  expect(output.hookSpecificOutput).toMatchObject({
    hookEventName: "PreToolUse",
    permissionDecision: "deny",
  })
  const reason: string = output.hookSpecificOutput.permissionDecisionReason
  expect(reason).toContain("`dispatch ask`")
  expect(reason).not.toContain("\n")
})

test("with Dispatch off, or for another tool, the hook prints nothing and Claude Code decides", async () => {
  const off = await runHook({})
  expect(off.exitCode).toBe(0)
  expect(off.stdout).toBe("")

  const other = await runHook(withDispatch, { ...askCall, tool_name: "Bash" })
  expect(other.exitCode).toBe(0)
  expect(other.stdout).toBe("")
})

test("the hook reads the Dispatch settings of the directory the call runs in, as the dispatch command does, not those of the session's start", async () => {
  const checkout = async (dispatch: Record<string, unknown>): Promise<string> => {
    const directory = makeDirectory()
    await mkdir(join(directory, ".envoy"))
    await writeFile(join(directory, ".envoy", "envoy.json"), JSON.stringify({ dispatch }))
    return directory
  }
  const on = await checkout({ serverUrl: "http://127.0.0.1:9", token: fixtureSecret("dsp") })
  const off = await checkout({ enabled: false })

  const intoOff = await runHook({ CLAUDE_PROJECT_DIR: on }, { ...askCall, cwd: off })
  expect(intoOff.exitCode).toBe(0)
  expect(intoOff.stdout).toBe("")

  const intoOn = await runHook({ CLAUDE_PROJECT_DIR: off }, { ...askCall, cwd: on })
  expect(intoOn.exitCode).toBe(0)
  expect(JSON.parse(intoOn.stdout).hookSpecificOutput.permissionDecision).toBe("deny")
})

test("a hook that cannot read its call exits 1 with no decision", async () => {
  const result = await runHook(withDispatch, "not json")

  expect(result.exitCode).toBe(1)
  expect(result.stdout).toBe("")
})

test("hooks.json runs the hook before AskUserQuestion alone, and nothing else before a tool call", () => {
  const runs = Object.entries(hooks.hooks).flatMap(([event, groups]) =>
    groups.flatMap((group: { matcher?: string; hooks: { args: string[] }[] }) =>
      group.hooks
        .filter((hook) => hook.args.includes("no-native-ask"))
        .map(() => [event, group.matcher]),
    ),
  )
  expect(runs).toEqual([["PreToolUse", "AskUserQuestion"]])
  expect(hooks.hooks).toHaveProperty("PreToolUse", [
    expect.objectContaining({ matcher: "AskUserQuestion" }),
  ])
})

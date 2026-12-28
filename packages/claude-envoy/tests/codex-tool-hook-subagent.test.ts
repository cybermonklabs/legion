import { expect, test } from "bun:test"
import { readdir } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { codexInboxDirectory, putInbox } from "../src/codex/codex-inbox"
import { codexFixtureCommand, FIXTURE_CODEX_THREAD as ROOT } from "./codex-launch-fixture"
import { recordedTakes } from "./recorded-takes"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-tool-hook-subagent")

// Codex names the root thread in session_id for every thread it hosts, and adds agent_id and
// agent_type when the tool ran in a spawned sub-agent (codex-rs/core/src/hook_runtime.rs).
function postToolUse(agent?: { readonly agent_id: string; readonly agent_type: string }) {
  return {
    session_id: ROOT,
    turn_id: "turn-1",
    ...agent,
    transcript_path: null,
    cwd: "/work",
    hook_event_name: "PostToolUse",
    model: "gpt-5",
    tool_name: "exec_command",
    tool_input: { cmd: "true" },
    tool_response: "",
    tool_use_id: "call-1",
  }
}

async function runHook(directory: string, input: object, registered = true) {
  const argv = [process.execPath, join(import.meta.dir, "../hooks/codex-tool-hook.ts")]
  const env = { PATH: process.env["PATH"] ?? "", HOME: directory, PLUGIN_DATA: directory, ...NO_TRANSPILER_CACHE }
  const launch = registered ? codexFixtureCommand(directory, argv, env) : undefined
  const child = Bun.spawn(launch ? [launch.command, ...launch.args] : argv, {
    env: launch?.env ?? env,
    stdin: new TextEncoder().encode(JSON.stringify(input)),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ])
  return { exitCode, stderr, stdout }
}

test("a sub-agent's PostToolUse leaves its root's message for the root's own PostToolUse", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, ROOT)
  await putInbox(inbox, {
    content: "message for the root",
    take: { sessionId: ROOT, messageId: "message-1" },
  })

  const unregistered = await runHook(directory, postToolUse(), false)
  expect(unregistered).toEqual({ exitCode: 0, stderr: "", stdout: "" })
  expect(await readdir(join(inbox, "waiting"))).toHaveLength(1)
  expect(await recordedTakes(directory, ROOT)).toEqual(new Set())

  const inChild = await runHook(
    directory,
    postToolUse({ agent_id: "child-thread", agent_type: "default" }),
  )
  expect(inChild).toEqual({ exitCode: 0, stderr: "", stdout: "" })
  expect(await readdir(join(inbox, "waiting"))).toHaveLength(1)
  expect(await recordedTakes(directory, ROOT)).toEqual(new Set())

  const inRoot = await runHook(directory, postToolUse())
  expect(inRoot.exitCode).toBe(0)
  expect(JSON.parse(inRoot.stdout).hookSpecificOutput.additionalContext).toContain(
    "message for the root",
  )
  expect(await recordedTakes(directory, ROOT)).toEqual(new Set(["message-1"]))
  expect(await runHook(directory, postToolUse())).toEqual({ exitCode: 0, stderr: "", stdout: "" })
  expect(await recordedTakes(directory, ROOT)).toEqual(new Set(["message-1"]))
})

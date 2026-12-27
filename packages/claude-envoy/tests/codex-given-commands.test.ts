import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { codexInboxDirectory, putInbox } from "../src/codex/codex-inbox"
import { codexRoleBindingPath } from "../src/legion/codex-role-binding"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const root = "01a16d62-8b29-72ab-88b3-77a7bc9478d2"
const child = "01a16d62-8b29-72ab-88b3-77a7bc9478d3"
const scratch = temporaryDirectories("codex-given-commands")

async function launch() {
  const home = scratch()
  const marker = join(home, "thread-7.json")
  const transcriptPath = join(home, "sessions", `rollout-${root}.jsonl`)
  await writeFile(marker, JSON.stringify({ threadId: root, transcriptPath }), { mode: 0o600 })
  await writeFile(
    codexRoleBindingPath(marker),
    JSON.stringify({ threadId: root, claimToken: "legion-widgets-7-tester" }),
    { mode: 0o600 },
  )
  return {
    env: {
      CODEX_HOME: home,
      LEGION_CODEX_THREAD_FILE: marker,
      LEGION_GENERATION: "7",
      PLUGIN_DATA: home,
    },
    given: `${marker}.given-commands`,
    home,
  }
}

async function afterTool(
  env: Readonly<Record<string, string>>,
  sessionId: string,
  toolUseId: string,
): Promise<{ readonly output: string; readonly errors: string }> {
  const hook = Bun.spawn([process.execPath, join(import.meta.dir, "../hooks/codex-tool-hook.ts")], {
    env: { PATH: process.env["PATH"] ?? "", ...NO_TRANSPILER_CACHE, ...env },
    stdin: new TextEncoder().encode(
      JSON.stringify({
        hook_event_name: "PostToolUse",
        session_id: sessionId,
        tool_name: "Bash",
        tool_use_id: toolUseId,
      }),
    ),
    stdout: "pipe",
    stderr: "pipe",
  })
  const [output, errors] = await Promise.all([
    new Response(hook.stdout).text(),
    new Response(hook.stderr).text(),
    hook.exited,
  ])
  return { output, errors }
}

test("PostToolUse records each command whose final output the worker's model was given", async () => {
  const { env, given } = await launch()
  await afterTool(env, root, "exec-1")
  await afterTool(env, root, "call_2")
  expect(await readFile(given, "utf8")).toBe("exec-1\ncall_2\n")
})

test("PostToolUse records no command of a subagent, and none in a session Legion did not start", async () => {
  const { env, given, home } = await launch()
  await afterTool(env, child, "exec-1")
  await afterTool({ CODEX_HOME: home, PLUGIN_DATA: home }, root, "exec-1")
  expect(existsSync(given)).toBe(false)
})

test("a message still reaches the model when its command cannot be recorded", async () => {
  const { env, given, home } = await launch()
  await mkdir(given)
  await putInbox(codexInboxDirectory(home, root), { content: "card text" })
  const { output, errors } = await afterTool(env, root, "exec-1")
  expect(output).toContain("card text")
  expect(errors).toContain("could not record the command that the model was given")
})

test("where the bridge delivers the messages, the hook adds none and still records the command", async () => {
  const { env, given, home } = await launch()
  await putInbox(codexInboxDirectory(home, root), { content: "card text" })
  const bridged = await afterTool(
    { ...env, LEGION_CLAUDE_INBOX: join(home, "inbox.sock") },
    root,
    "exec-1",
  )
  expect(bridged).toEqual({ output: "", errors: "" })
  expect(await readFile(given, "utf8")).toBe("exec-1\n")
  expect(
    (await afterTool(env, root, "exec-2")).output,
    "the message waits for its other way",
  ).toContain("card text")
})

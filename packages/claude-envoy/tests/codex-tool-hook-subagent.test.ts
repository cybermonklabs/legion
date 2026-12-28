import { expect, test } from "bun:test"
import { readdir } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { type CodexInboxItem, codexInboxDirectory, putInbox } from "../src/codex/codex-inbox"
import { codexFixtureCommand } from "./codex-launch-fixture"
import { recordedTakes } from "./recorded-takes"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-tool-hook-subagent")

const ROOT = "019bff36-a138-7711-84e7-8179c9080701"
const CHILD = "019bff36-a138-7711-84e7-8179c9080702"
const REVIEW = "019bff36-a138-7711-84e7-8179c9080703"
const WORKER = "019bff36-a138-7711-84e7-8179c9080704"
const REVERTED = "019bff36-a138-7711-84e7-8179c9080705"
const SESSIONS = "/codex-home/sessions/2025/01/03"

function rollout(name: string, directory = SESSIONS) {
  return `${directory}/rollout-2025-01-03T12-00-00-${name}.jsonl`
}

interface Caller {
  readonly session_id?: string
  readonly transcript_path?: string | null
  readonly agent_id?: string
  readonly agent_type?: string
}

function postToolUse(caller: Caller) {
  return {
    session_id: ROOT,
    turn_id: "turn-1",
    ...caller,
    cwd: "/work",
    hook_event_name: "PostToolUse",
    model: "gpt-5.5",
    permission_mode: "bypassPermissions",
    tool_name: "Bash",
    tool_input: { command: "true" },
    tool_response: "",
    tool_use_id: "call-1",
  }
}

async function runHook(directory: string, caller: Caller) {
  const launch = codexFixtureCommand(
    directory,
    [process.execPath, "--no-env-file", "--config=/dev/null", join(import.meta.dir, "../hooks/codex-tool-hook.ts")],
    { HOME: directory, PATH: process.env["PATH"] ?? "", PLUGIN_DATA: directory, ...NO_TRANSPILER_CACHE },
    [caller.session_id ?? ROOT],
  )
  const child = Bun.spawn(
    [launch.command, ...launch.args],
    {
      env: launch.env,
      stdin: new TextEncoder().encode(JSON.stringify(postToolUse(caller))),
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ])
  return { exitCode, stderr, stdout }
}

function inboxMessage(root: string, messageId = "message-1"): CodexInboxItem {
  return { content: "message for the root", take: { sessionId: root, messageId } }
}

const message = inboxMessage(ROOT)

async function waitingMessage(directory: string, root = ROOT) {
  const inbox = codexInboxDirectory(directory, root)
  await putInbox(inbox, inboxMessage(root))
  return inbox
}

async function expectRootTakes(
  directory: string,
  transcriptPath: string,
  root = ROOT,
  messageId = "message-1",
) {
  const inRoot = await runHook(directory, { session_id: root, transcript_path: transcriptPath })
  expect({ exitCode: inRoot.exitCode, stderr: inRoot.stderr }).toEqual({ exitCode: 0, stderr: "" })
  const output = JSON.parse(inRoot.stdout).hookSpecificOutput
  expect(output.hookEventName).toBe("PostToolUse")
  expect(typeof output.additionalContext).toBe("string")
  expect(output.additionalContext).toContain("message for the root")
  expect(await readdir(join(codexInboxDirectory(directory, root), "waiting"))).toEqual([])
  expect(await recordedTakes(directory, root)).toEqual(new Set([messageId]))
}

test.each([
  [
    "a spawned sub-agent",
    { agent_id: CHILD, agent_type: "default", transcript_path: rollout(CHILD) },
  ],
  [
    "a spawned sub-agent whose rollout names the root thread",
    { agent_id: CHILD, agent_type: "default", transcript_path: rollout(ROOT) },
  ],
  ["the inline /review delegate", { transcript_path: rollout(REVIEW) }],
  ["a hosted worker", { transcript_path: rollout(WORKER) }],
] as const)(
  "%s leaves the root's message for the root's own PostToolUse",
  async (_, caller) => {
    const directory = scratch()
    const inbox = await waitingMessage(directory)

    expect(await runHook(directory, caller)).toEqual({ exitCode: 0, stderr: "", stdout: "" })
    expect(await readdir(join(inbox, "waiting"))).toHaveLength(1)
    expect(await recordedTakes(directory, ROOT)).toEqual(new Set())

    await expectRootTakes(directory, rollout(ROOT))
  },
)

test.each([
  ["a new root", rollout(ROOT)],
  ["a reverted root", rollout(`${ROOT}_${REVERTED}`)],
  ["an archived root", rollout(ROOT, "/codex-home/archived_sessions")],
  ["a root whose rollout Codex names compressed", `${rollout(ROOT)}.zst`],
])("%s takes its message from its own PostToolUse", async (_, transcriptPath) => {
  const directory = scratch()
  await waitingMessage(directory)
  await expectRootTakes(directory, transcriptPath)
})

test.each([
  ["no transcript_path", {}],
  ["a null transcript_path", { transcript_path: null }],
  ["an empty transcript_path", { transcript_path: "" }],
  ["a transcript that is not a rollout", { transcript_path: `${SESSIONS}/${ROOT}.jsonl` }],
  [
    "a rollout name with another extension",
    { transcript_path: `${SESSIONS}/rollout-2025-01-03T12-00-00-${ROOT}.json` },
  ],
  [
    "a rollout name with an impossible date",
    { transcript_path: `${SESSIONS}/rollout-2025-02-30T12-00-00-${ROOT}.jsonl` },
  ],
  [
    "a rollout name with an impossible time",
    { transcript_path: `${SESSIONS}/rollout-2025-01-03T24-00-00-${ROOT}.jsonl` },
  ],
  ["a rollout name with an empty rollout ID", { transcript_path: rollout(`${ROOT}_`) }],
] as const)(
  "a PostToolUse with %s takes nothing, and the turn-end sweep queues the message",
  async (_, caller) => {
    const directory = scratch()
    const inbox = codexInboxDirectory(directory, ROOT)
    const queued: CodexInboxItem[] = []
    const delivery = createCodexDelivery({
      inboxDirectory: () => inbox,
      sessionId: () => ROOT,
      queue: async (item) => {
        queued.push(item)
      },
      warn: (text) => {
        throw new Error(text)
      },
    })
    try {
      delivery.turnStarted()
      const delivered = delivery.deliver(message)
      await until(
        "the root's message to wait in its inbox",
        async () => (await readdir(join(inbox, "waiting")).catch(() => [])).length === 1,
      )

      expect(await runHook(directory, caller)).toEqual({ exitCode: 0, stderr: "", stdout: "" })
      expect(await recordedTakes(directory, ROOT)).toEqual(new Set())
      expect(queued).toEqual([])

      await delivery.turnEnded()
      await delivered
      expect(queued).toEqual([message])
    } finally {
      await delivery.stop()
    }
  },
)

test("a root with an uppercase session_id takes its message from its own PostToolUse", async () => {
  const directory = scratch()
  const upperRoot = ROOT.toUpperCase()
  await waitingMessage(directory, upperRoot)
  await expectRootTakes(directory, rollout(ROOT), upperRoot)
})

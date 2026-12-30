import { describe, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import {
  type AgentStreamFrame,
  type AgentStreamPart,
  type AgentStreamToolResult,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { until } from "@legion/test-fixtures/wait"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import {
  CODEX_CALLS_KEPT,
  CODEX_DETAILS_KEPT,
  CodexToolFacts,
  codexToolDescriber,
} from "../src/codex/codex-tool-kinds"
import { transcriptReader } from "../src/codex/codex-transcript"
import { replayRequest, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"

const SESSION = "codex-tool-kinds"
const FIXTURES = join(import.meta.dir, "fixtures", "codex")

type ToolCallPart = Extract<AgentStreamPart, { type: "tool-call" }>

function lines(name: string): string[] {
  return readFileSync(join(FIXTURES, name), "utf8").trimEnd().split("\n")
}

interface Shown {
  readonly live: AgentStreamFrame[]
  readonly replay: AgentStreamFrame[]
}

async function shown(rollout: readonly string[]): Promise<Shown> {
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    connection: nats,
    now: () => 1_798_500_000_000,
    sessionId: SESSION,
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
  })
  const frames = (): AgentStreamFrame[] =>
    nats.published
      .filter((entry) => entry.subject === agentStreamFramesSubject(SESSION))
      .map((entry) => JSON.parse(new TextDecoder().decode(entry.data)))
  try {
    nats.emit(agentStreamControlSubject(SESSION), JSON.stringify(watchRequest))
    await until("a viewer watches", () => frames().some((frame) => frame.kind === "settings"))
    const read = transcriptReader()
    for (const line of rollout) for (const event of read(line)) stream.event(event)
    const live = frames()
    nats.emit(agentStreamControlSubject(SESSION), JSON.stringify(replayRequest), "_INBOX.kinds")
    const reply = await until("the replay", () =>
      nats.published.find((entry) => entry.subject === "_INBOX.kinds"),
    )
    const replay = JSON.parse(new TextDecoder().decode(reply.data))
    return { live, replay: replay.frames }
  } finally {
    stream.stop()
    await nats.close()
  }
}

function calls(frames: readonly AgentStreamFrame[]): Map<string, ToolCallPart> {
  const found = new Map<string, ToolCallPart>()
  for (const frame of frames) {
    if (frame.kind !== "message") continue
    for (const part of frame.message.parts) {
      if (part.type === "tool-call") found.set(part.toolCallId, part)
    }
  }
  return found
}

function results(frames: readonly AgentStreamFrame[]): Map<string, AgentStreamToolResult> {
  const found = new Map<string, AgentStreamToolResult>()
  for (const frame of frames) {
    if (frame.kind === "tool-result") found.set(frame.result.toolCallId, frame.result)
  }
  return found
}

function callLine(payload: object, timestamp = "2026-12-28T22:23:02.100Z"): string {
  return JSON.stringify({ payload, timestamp, type: "response_item" })
}

function itemLine(
  item: object,
  times: object = {},
  timestamp = "2026-12-28T22:23:02.200Z",
): string {
  return JSON.stringify({
    payload: { item, type: "item_completed", ...times },
    timestamp,
    type: "event_msg",
  })
}

function outputLine(callId: string, output: unknown, timestamp = "2026-12-28T22:23:02.300Z") {
  return JSON.stringify({
    payload: { call_id: callId, output, type: "function_call_output" },
    timestamp,
    type: "response_item",
  })
}

const PATCH = [
  "*** Begin Patch",
  "*** Update File: notes.txt",
  "@@",
  "-alpha",
  "+beta",
  "*** End Patch",
  "",
].join("\n")

const PATCH_CALL = [
  callLine({
    call_id: "patch_1",
    id: "ctc_patch_1",
    input: PATCH,
    name: "apply_patch",
    type: "custom_tool_call",
  }),
  itemLine(
    {
      changes: {
        "notes.txt": {
          move_path: null,
          type: "update",
          unified_diff: "@@ -1 +1 @@\n-alpha\n+beta\n",
        },
      },
      id: "patch_1",
      status: "completed",
      type: "FileChange",
    },
    { completed_at_ms: 1_798_496_600_020, started_at_ms: 1_798_496_600_010 },
  ),
  JSON.stringify({
    payload: { call_id: "patch_1", output: "Success.", type: "custom_tool_call_output" },
    timestamp: "2026-12-28T22:23:02.300Z",
    type: "response_item",
  }),
]

describe("the kind of a Codex tool call", () => {
  test("a shell call is execute, with its command and its working directory", async () => {
    const { live } = await shown(lines("failed-calls-0.174.0.jsonl"))
    expect(calls(live).get("shell_fail")).toMatchObject({
      kind: "execute",
      view: { command: "echo boom >&2; exit 3", kind: "execute" },
    })
    expect(calls(live).get("shell_missing")?.view).toEqual({
      command: "ls",
      cwd: "/no/such/dir",
      kind: "execute",
    })
  })

  test("a tool of an MCP server is other, also when it carries the name of a Codex tool", async () => {
    const renamed = lines("failed-calls-0.174.0.jsonl").map((line) =>
      line.replace('"name":"broken"', '"name":"exec_command"'),
    )
    const { live } = await shown(renamed)
    const call = calls(live).get("mcp_fail")
    expect(call?.kind).toBe("other")
    expect(call?.view).toBeUndefined()
  })

  test("a patch is an edit of the file it names, and its result holds the hunks Codex applied", async () => {
    const { live } = await shown(PATCH_CALL)
    expect(calls(live).get("patch_1")).toMatchObject({
      kind: "edit",
      view: { kind: "edit", path: "notes.txt" },
    })
    expect(results(live).get("patch_1")?.view).toEqual({
      diff: {
        files: [
          {
            hunks: [
              {
                lines: [
                  { kind: "removed", text: "alpha" },
                  { kind: "added", text: "beta" },
                ],
                newStart: 1,
                oldStart: 1,
              },
            ],
            path: "notes.txt",
          },
        ],
      },
      kind: "edit",
    })
  })

  test("a plan update is a plan, and its result holds what the update changed", async () => {
    const { live } = await shown(lines("work-0.174.0-collaboration.jsonl"))
    expect(calls(live).get("plan_1")?.view).toEqual({
      kind: "plan",
      plan: {
        entries: [
          { content: "Read the notes", status: "in_progress" },
          { content: "Write the summary", status: "pending" },
        ],
      },
    })
    expect(results(live).get("plan_2")?.view).toEqual({
      changes: [
        { content: "Read the notes", from: "in_progress", to: "completed" },
        { content: "Write the summary", from: "pending", to: "completed" },
      ],
      kind: "plan",
      plan: {
        entries: [
          { content: "Read the notes", status: "completed" },
          { content: "Write the summary", status: "completed" },
        ],
      },
    })
  })

  test("a collaboration tool is a subagent, and a spawn names the task by its name", async () => {
    const { live } = await shown(lines("work-0.174.0-collaboration.jsonl"))
    expect(calls(live).get("spawn_1")).toMatchObject({
      kind: "subagent",
      view: { kind: "subagent", tasks: [{ title: "notes_checker" }] },
    })
    expect(calls(live).get("wait_1")?.kind).toBe("subagent")
  })

  test("a spawn of the older multi-agent tools is a subagent, with and without its namespace, named by the first line of its message", async () => {
    const { live } = await shown(lines("work-0.174.0-multi-agent-v1.jsonl"))
    expect(calls(live).get("spawn_1")?.view).toEqual({
      kind: "subagent",
      tasks: [{ title: "CHILD-TASK: check the notes" }],
    })
    const bare = lines("work-0.174.0-multi-agent-v1.jsonl").map((line) =>
      line.replace('"namespace":"multi_agent_v1",', ""),
    )
    expect(calls((await shown(bare)).live).get("spawn_1")?.kind).toBe("subagent")
  })

  test("a web search is a fetch of its query, a tool search a search, a picture a read", async () => {
    const kinds = lines("rollout-kinds.jsonl")
    const { live } = await shown([
      ...kinds,
      callLine({
        arguments: JSON.stringify({ path: "/srv/fixture-repo/shot.png" }),
        call_id: "view_1",
        id: "fc_view_1",
        name: "view_image",
        type: "function_call",
      }),
    ])
    expect(calls(live).get("web-search")?.view).toEqual({
      kind: "fetch",
      query: "Codex rollout format",
    })
    expect(calls(live).get("search-call")?.view).toEqual({
      kind: "search",
      query: "find the project tool",
    })
    expect(calls(live).get("view_1")?.view).toEqual({
      kind: "read",
      path: "/srv/fixture-repo/shot.png",
    })
    expect(calls(live).get("shell-call")?.view).toEqual({
      command: "printf shell",
      cwd: "/work/new-project",
      kind: "execute",
    })
    expect(calls(live).get("custom-call")?.kind).toBe("edit")
    expect(calls(live).get("custom-call")?.view).toBeUndefined()
    expect(calls(live).get("image-generation")?.kind).toBe("other")
    expect(calls(live).get("context-remaining-call")?.kind).toBe("other")
  })

  test("a code-mode script is an execute call whose command is the script, with no start, end or exit code of its own", async () => {
    const { live, replay } = await shown(lines("work-0.174.0-code-mode.jsonl"))
    const call = calls(live).get("exec_1")
    expect(call?.kind).toBe("execute")
    expect(call?.view).toMatchObject({ kind: "execute" })
    expect(call?.view).toMatchObject({
      command: expect.stringContaining("tools.update_plan") as unknown as string,
    })
    expect(calls(replay).get("exec_1")?.startedAt).toBeUndefined()
    expect(results(live).get("exec_1")?.endedAt).toBe(results(live).get("exec_1")?.at ?? 0)
    expect(results(live).get("exec_1")?.view).toBeUndefined()
  })

  test("a local shell call loses its wrapper only when a known shell runs the command, and any other program keeps its whole command, quoted where an argument needs it", async () => {
    const shell = (callId: string, command: readonly string[]): string =>
      callLine({
        action: { command, type: "exec", working_directory: "/work" },
        call_id: callId,
        id: `lsc_${callId}`,
        type: "local_shell_call",
      })
    const { live } = await shown([
      shell("sh", ["/bin/sh", "-c", "echo 1"]),
      shell("bash", ["bash", "-lc", "echo 2"]),
      shell("zsh", ["/usr/bin/zsh", "-c", "echo 3"]),
      shell("dash", ["dash", "-c", "echo 4"]),
      shell("python", ["python3", "-c", "print(5)"]),
      shell("node", ["/usr/bin/node", "-c", "x.js"]),
      shell("one", ["printf", "%s", "a b"]),
      shell("two", ["printf", "%s", "a", "b"]),
    ])
    const commands = [...calls(live).values()].map((call) =>
      call.view?.kind === "execute" ? call.view.command : undefined,
    )
    expect(commands).toEqual([
      "echo 1",
      "echo 2",
      "echo 3",
      "echo 4",
      "python3 -c 'print(5)'",
      "/usr/bin/node -c x.js",
      "printf %s 'a b'",
      "printf %s a b",
    ])
  })
})

describe("the state of a Codex tool call", () => {
  test("a call whose command failed says failed, with the code the command left with", async () => {
    const { live } = await shown(lines("failed-calls-0.174.0.jsonl"))
    expect(results(live).get("shell_fail")).toMatchObject({
      endedAt: 1_798_496_582_339,
      isError: true,
      status: "failed",
      view: { exitCode: 3, kind: "execute" },
    })
    expect(results(live).get("shell_missing")?.view).toEqual({ exitCode: -1, kind: "execute" })
    expect(results(live).get("shell_ok")).toMatchObject({
      isError: false,
      status: "completed",
      view: { exitCode: 0, kind: "execute" },
    })
  })

  test("a live call carries no start time, which Codex writes only when the command ends, and its replay does", async () => {
    const { live, replay } = await shown(lines("failed-calls-0.174.0.jsonl"))
    expect(calls(live).get("shell_fail")?.startedAt).toBeUndefined()
    expect(calls(replay).get("shell_fail")?.startedAt).toBe(1_798_496_582_328)
    expect(calls(live).get("shell_fail")?.status).toBeUndefined()
  })

  test("a rollout that keeps no record of the call's own run carries no exit code, start or end of its own", async () => {
    const legacy = lines("failed-calls-0.174.0.jsonl").filter(
      (line) => !line.includes('"type":"item_completed"'),
    )
    const { live, replay } = await shown(legacy)
    const result = results(live).get("shell_fail")
    expect(result?.view).toBeUndefined()
    expect(result?.endedAt).toBe(result?.at ?? 0)
    expect(calls(replay).get("shell_fail")?.startedAt).toBeUndefined()
    expect(calls(live).get("shell_fail")?.kind).toBe("execute")
  })

  test("a command whose record comes after its result keeps the state the result gave it", async () => {
    const { live, replay } = await shown(lines("late-failures-0.174.0.jsonl"))
    expect(results(live).get("ok_wait")).toMatchObject({
      isError: false,
      status: "completed",
      view: { exitCode: 0, kind: "execute" },
    })
    expect(results(live).get("child_holds_output_0")?.status).toBe("failed")
    expect(results(replay).get("outlives_first_result")?.view).toEqual({
      exitCode: 4,
      kind: "execute",
    })
  })

  test("a record of another call does not describe the call it does not name", async () => {
    const mixed = [
      callLine({
        arguments: '{"cmd":"echo one"}',
        call_id: "one",
        id: "fc_one",
        name: "exec_command",
        type: "function_call",
      }),
      itemLine(
        {
          command: ["/bin/bash", "-lc", "echo two"],
          exit_code: 9,
          id: "two",
          status: "completed",
          type: "CommandExecution",
        },
        { completed_at_ms: 1_798_496_600_900, started_at_ms: 1_798_496_600_800 },
      ),
      outputLine("one", "Process exited with code 0\nOutput:\none\n"),
    ]
    const { live, replay } = await shown(mixed)
    expect(results(live).get("one")?.view).toBeUndefined()
    expect(calls(replay).get("one")?.startedAt).toBeUndefined()
  })

  test("a command whose successful record comes after its result keeps its own row's end and no exit code, live and in a replay", async () => {
    const { live, replay } = await shown([
      callLine({
        arguments: '{"cmd":"exit 0"}',
        call_id: "late_ok",
        id: "fc_late_ok",
        name: "exec_command",
        type: "function_call",
      }),
      outputLine("late_ok", "done", "2026-12-28T22:23:02.300Z"),
      itemLine(
        { exit_code: 0, id: "late_ok", status: "completed", type: "CommandExecution" },
        { completed_at_ms: 1_798_496_582_220, started_at_ms: 1_798_496_582_110 },
        "2026-12-28T22:23:02.400Z",
      ),
    ])
    for (const frames of [live, replay]) {
      const result = results(frames).get("late_ok")
      expect(result?.endedAt).toBe(result?.at ?? 0)
      expect(result?.view).toBeUndefined()
    }
  })
})

function describedRun(facts: CodexToolFacts, callId: string, name: string, args: unknown): void {
  facts.event({
    arguments: typeof args === "string" ? args : JSON.stringify(args),
    at: 1,
    callId,
    id: `fc_${callId}`,
    kind: "tool-call",
    name,
  })
  facts.event({
    at: 4,
    callId,
    ...(name === "apply_patch"
      ? {
          changes: [
            { change: "update" as const, path: "notes.txt", text: "@@ -1 +1 @@\n-a\n+b\n" },
          ],
        }
      : { exitCode: 5 }),
    endedAt: 3,
    kind: "tool-item",
    startedAt: 2,
  })
}

function outcome(callId: string, toolName: string) {
  return {
    content: [],
    details: undefined,
    isError: false,
    timestamp: 9,
    toolCallId: callId,
    toolName,
  }
}

describe("what a Codex session keeps to describe its calls", () => {
  const plan = (step: string) => ({ plan: [{ status: "pending", step }] })

  test(`the kind, start, end and exit code of the newest ${CODEX_CALLS_KEPT} calls, and the changed lines and plan changes of the newest ${CODEX_DETAILS_KEPT} edits and plan updates`, () => {
    const facts = new CodexToolFacts()
    const describer = codexToolDescriber((id) => facts.get(id))
    describedRun(facts, "plan_0", "update_plan", plan("first"))
    describedRun(facts, "patch_0", "apply_patch", PATCH)
    describedRun(facts, "run_0", "exec_command", { cmd: "exit 5" })
    for (let index = 0; index < CODEX_DETAILS_KEPT - 2; index += 1) {
      describedRun(facts, `edit_${index}`, "apply_patch", PATCH)
    }
    expect(describer.result(outcome("patch_0", "apply_patch")).view?.kind).toBe("edit")
    describedRun(facts, "edit_last", "apply_patch", PATCH)
    describedRun(facts, "plan_last", "update_plan", plan("last"))
    expect(describer.result(outcome("patch_0", "apply_patch"))).toEqual({ endedAt: 3 })
    expect(describer.result(outcome("plan_0", "update_plan"))).toEqual({ endedAt: 3 })
    expect(
      describer.call({ arguments: plan("first"), id: "plan_0", name: "update_plan" }).view,
    ).toEqual({ kind: "plan", plan: { entries: [{ content: "first", status: "pending" }] } })
    for (let index = CODEX_DETAILS_KEPT + 2; index < CODEX_CALLS_KEPT - 1; index += 1) {
      describedRun(facts, `run_${index}`, "exec_command", { cmd: "true" })
    }
    expect(
      describer.call({ arguments: plan("first"), id: "plan_0", name: "update_plan" }).kind,
    ).toBe("plan")
    expect(describer.started?.("run_0")).toBe(2)
    expect(describer.result(outcome("run_0", "exec_command"))).toEqual({
      endedAt: 3,
      view: { exitCode: 5, kind: "execute" },
    })
    describedRun(facts, "run_newest", "exec_command", { cmd: "true" })
    expect(describer.call({ arguments: plan("first"), id: "plan_0", name: "update_plan" })).toEqual(
      {},
    )
    expect(describer.call({ arguments: PATCH, id: "patch_0", name: "apply_patch" }).kind).toBe(
      "edit",
    )
  })

  test("a plan made after a turn began on a finished plan removes nothing, and one after an unfinished plan does", () => {
    const facts = new CodexToolFacts()
    const describer = codexToolDescriber((id) => facts.get(id))
    const changes = (callId: string) => {
      const { view } = describer.result(outcome(callId, "update_plan"))
      return view?.kind === "plan" ? view.changes : undefined
    }
    const turn = (turnId: string) => facts.event({ at: 1, kind: "turn-started", turnId })
    const finished = { plan: [{ status: "completed", step: "old" }] }
    describedRun(facts, "plan_1", "update_plan", finished)
    turn("turn-2")
    describedRun(facts, "plan_2", "update_plan", plan("next"))
    expect(changes("plan_2")).toEqual([{ content: "next", to: "pending" }])
    turn("turn-3")
    describedRun(facts, "plan_3", "update_plan", plan("last"))
    expect(changes("plan_3")).toEqual([
      { content: "last", to: "pending" },
      { content: "next", from: "pending" },
    ])
  })

  test("a plan's call shows the plan its own arguments give", () => {
    const facts = new CodexToolFacts()
    describedRun(facts, "plan_1", "update_plan", plan("recorded"))
    const view = codexToolDescriber((id) => facts.get(id)).call({
      arguments: plan("given"),
      id: "plan_1",
      name: "update_plan",
    }).view
    expect(view).toEqual({
      kind: "plan",
      plan: { entries: [{ content: "given", status: "pending" }] },
    })
  })
})

import { expect, spyOn, test } from "bun:test"
import { readdirSync, readFileSync } from "node:fs"
import * as fs from "node:fs/promises"
import { appendFile, mkdir, rename, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPlanEntry,
  type AgentStreamPlanFrame,
  type AgentStreamReplay,
  type AgentStreamSubagentsFrame,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, span, until } from "@legion/test-fixtures/wait"
import { waitForTranscript } from "../src/claude-session"
import { ClaudeWork } from "../src/claude-work"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { followCodexChild } from "../src/codex/codex-child-rollouts"
import { followRollout } from "../src/codex/codex-history"
import { processStartedAt } from "../src/codex/codex-process-reads"
import type { TranscriptFollower } from "../src/codex/codex-transcript"
import {
  CLEARED,
  conversationFrames,
  historyRequest,
  replayRequest,
  running,
  SESSION,
  watchRequest,
} from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"
import { rowWithoutToolFields } from "./codex-tool-fields"

const FIXTURES = join(import.meta.dir, "fixtures")
const temp = temporaryDirectories("live-view-work-")
const decoder = new TextDecoder()

const BEFORE_ROWS = Date.parse("2026-12-28T21:00:00.000Z")
const AFTER_ROWS = Date.parse("2026-12-28T22:00:00.000Z")

type WorkFrame = AgentStreamPlanFrame | AgentStreamSubagentsFrame

function fixture(name: string): string[] {
  return readFileSync(join(FIXTURES, name), "utf8").trimEnd().split("\n")
}

function claudeRows(
  keep: (line: string, index: number) => boolean = () => true,
  name = "claude/work-2.1.311-tasks.jsonl",
): string {
  const rows = fixture(name)
    .filter(keep)
    .map((line) => {
      const row = JSON.parse(line) as Record<string, unknown>
      if ("sessionId" in row) row["sessionId"] = SESSION
      return JSON.stringify(row)
    })
  return `${rows.join("\n")}\n`
}

async function claudeConfig(rows: string): Promise<string> {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), rows)
  return configDir
}

function isWork(frame: AgentStreamFrame): frame is WorkFrame {
  return frame.kind === "plan" || frame.kind === "subagents"
}

function workFrames(
  nats: FakeNats,
  session: string,
  after = -1,
  upTo = Number.POSITIVE_INFINITY,
): WorkFrame[] {
  return nats.published
    .slice(after + 1, upTo)
    .filter((message) => message.subject === agentStreamFramesSubject(session))
    .map((message) => JSON.parse(decoder.decode(message.data)) as AgentStreamFrame)
    .filter(isWork)
}

function repliedAt(nats: FakeNats, reply: string): number {
  const at = nats.published.findIndex((message) => message.subject === reply)
  if (at === -1) throw new Error(`nothing answered ${reply}`)
  return at
}

function workAfterReply(nats: FakeNats, session: string, reply: string): WorkFrame[] {
  return workFrames(nats, session, repliedAt(nats, reply))
}

function workBeforeReply(nats: FakeNats, session: string, reply: string, after = -1): WorkFrame[] {
  return workFrames(nats, session, after, repliedAt(nats, reply))
}

function shown(frames: readonly WorkFrame[]) {
  const plan = frames.findLast((frame) => frame.kind === "plan")
  const subagents = frames.findLast((frame) => frame.kind === "subagents")
  return {
    plan: plan?.kind === "plan" ? plan.entries : undefined,
    subagents: subagents?.kind === "subagents" ? subagents.subagents : undefined,
  }
}

const FINISHED_PLAN: AgentStreamPlanEntry[] = [
  { content: "Read the notes", status: "completed" },
  { content: "Write the summary", status: "completed" },
]

test("a Claude Code session sends its to-do list and subagents, and both again after each replay it answers", async () => {
  const configDir = await claudeConfig(claudeRows())
  const live = running(undefined, SESSION, {
    now: () => BEFORE_ROWS,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, replayRequest, "_INBOX.first")
    await until("the first replay", () => live.answered("_INBOX.first"))
    expect(workAfterReply(live.nats, SESSION, "_INBOX.first").map(({ kind }) => kind)).toEqual(
      expect.arrayContaining(["plan", "subagents"]),
    )
    await until(
      "the finished to-do list and the subagent whose end started the last turn",
      () =>
        JSON.stringify(shown(workFrames(live.nats, SESSION)).plan) ===
          JSON.stringify(FINISHED_PLAN) &&
        JSON.stringify(
          shown(workFrames(live.nats, SESSION)).subagents?.map(({ state }) => state),
        ) === JSON.stringify(["completed"]),
    )
    await live.control(SESSION, replayRequest, "_INBOX.second")
    await until("the second replay", () => live.answered("_INBOX.second"))
    const again = workAfterReply(live.nats, SESSION, "_INBOX.second")
    expect(again.map(({ kind }) => kind)).toEqual(["plan", "subagents"])
    expect(shown(again).plan).toEqual(FINISHED_PLAN)
    expect(shown(again).subagents?.map(({ id, state }) => [id, state])).toEqual([
      ["toolu_msg_007_1", "completed"],
    ])
    expect(live.warnings.filter((warning) => warning.includes("work row"))).toEqual([])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a restarted Claude Code host sends the newest list and shows an unended subagent as incomplete", async () => {
  const configDir = await claudeConfig(
    claudeRows(
      (line) => !(line.includes("<task-notification>") && line.includes("toolu_msg_007_1")),
    ),
  )
  const live = running(undefined, SESSION, {
    now: () => AFTER_ROWS,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until(
      "the restored to-do list",
      () =>
        JSON.stringify(shown(workFrames(live.nats, SESSION)).plan) ===
        JSON.stringify(FINISHED_PLAN),
    )
    expect(shown(workFrames(live.nats, SESSION)).subagents?.[1]).toEqual({
      agent: "general-purpose",
      endedAt: AFTER_ROWS,
      id: "toolu_msg_007_1",
      startedAt: Date.parse("2026-12-28T21:24:14.169Z"),
      state: "incomplete",
      title: "Check the summary",
      toolCallId: "toolu_msg_007_1",
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a new Claude Code session sends both frames empty, and a moved session drops the earlier work", async () => {
  const fresh = running(undefined, SESSION, {
    transcript: { configDir: temp(), sessionId: SESSION },
  })
  try {
    await fresh.control(SESSION, watchRequest)
    expect(shown(workFrames(fresh.nats, SESSION))).toEqual({ plan: [], subagents: [] })
  } finally {
    fresh.runner.stop()
    fresh.mod.close()
  }

  const configDir = await claudeConfig(claudeRows())
  const live = running(undefined, SESSION, {
    now: () => BEFORE_ROWS,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until(
      "the first session's to-do list",
      () => (shown(workFrames(live.nats, SESSION)).plan?.length ?? 0) > 0,
    )
    live.mod.moveSession(CLEARED)
    await live.control(CLEARED, watchRequest)
    await until("the moved session's work frames", () => {
      const moved = shown(workFrames(live.nats, CLEARED))
      return moved.plan !== undefined && moved.subagents !== undefined
    })
    expect(shown(workFrames(live.nats, CLEARED))).toEqual({ plan: [], subagents: [] })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a Claude Code host that stops sends each subagent still running as incomplete, and a moved session leaves it running, since Claude Code runs it on", async () => {
  const lines = fixture("claude/work-2.1.311-tasks.jsonl")
  const launched = lines.findIndex((line) => line.includes('"tool_use_id": "toolu_msg_007_1"'))
  const configDir = await claudeConfig(claudeRows((_line, index) => index <= launched))
  for (const how of ["stops", "moves"]) {
    const live = running(undefined, SESSION, {
      now: () => BEFORE_ROWS,
      transcript: { configDir, sessionId: SESSION },
    })
    try {
      await live.control(SESSION, watchRequest)
      await until(
        "the running background subagent",
        () => shown(workFrames(live.nats, SESSION)).subagents?.[1]?.state === "running",
      )
      if (how === "stops") live.runner.stop()
      else live.mod.moveSession(CLEARED)
      expect(shown(workFrames(live.nats, SESSION)).subagents?.[1]).toMatchObject(
        how === "stops"
          ? { endedAt: BEFORE_ROWS, id: "toolu_msg_007_1", state: "incomplete" }
          : { id: "toolu_msg_007_1", state: "running" },
      )
    } finally {
      live.runner.stop()
      live.mod.close()
    }
  }
})

test("a Claude Code host that moves back to an earlier session shows a subagent with no recorded end as running, since Claude Code runs it on over the switch", async () => {
  const lines = fixture("claude/work-2.1.311-tasks.jsonl")
  const launched = lines.findIndex((line) => line.includes('"tool_use_id": "toolu_msg_007_1"'))
  const configDir = await claudeConfig(claudeRows((_line, index) => index <= launched))
  let clock = BEFORE_ROWS
  const live = running(undefined, SESSION, {
    now: () => clock,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until(
      "the running background subagent",
      () => shown(workFrames(live.nats, SESSION)).subagents?.[1]?.state === "running",
    )
    live.mod.moveSession(CLEARED)
    clock = AFTER_ROWS
    const before = live.nats.published.length
    live.mod.moveSession(SESSION)
    await live.control(SESSION, watchRequest)
    await until(
      "the first session's subagents again",
      () => (shown(workFrames(live.nats, SESSION, before - 1)).subagents?.length ?? 0) > 1,
    )
    expect(shown(workFrames(live.nats, SESSION, before - 1)).subagents?.[1]).toEqual({
      agent: "general-purpose",
      id: "toolu_msg_007_1",
      startedAt: Date.parse("2026-12-28T21:24:14.169Z"),
      state: "running",
      title: "Check the summary",
      toolCallId: "toolu_msg_007_1",
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a restarted Claude Code host lets go an end whose notice the old process never delivered", async () => {
  const name = "claude/work-2.1.311-restart-queued.jsonl"
  const resumed = fixture(name).findIndex((line) => line.includes('"2026-12-29T05:06:06.120Z"'))
  const configDir = await claudeConfig(claudeRows((_line, index) => index < resumed, name))
  const live = running(undefined, SESSION, {
    now: () => Date.parse("2026-12-29T05:06:06.000Z"),
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until(
      "the restored subagent",
      () => shown(workFrames(live.nats, SESSION)).subagents?.[0]?.state === "completed",
    )
    await live.control(SESSION, replayRequest, "_INBOX.restored")
    await until("the replay after the restart", () => live.answered("_INBOX.restored"))
    const read = {
      attachment: { type: "date" },
      isSidechain: false,
      sessionId: SESSION,
      timestamp: "2026-12-29T05:06:08.000Z",
      type: "attachment",
      uuid: "read-through",
    }
    await appendFile(
      join(configDir, "projects", "-workspace", `${SESSION}.jsonl`),
      `${claudeRows((_line, index) => index >= resumed, name)}${JSON.stringify(read)}\n`,
    )
    await until("the row after the last prompt", () =>
      live.nats.published.some(
        (message) =>
          message.subject === agentStreamFramesSubject(SESSION) &&
          decoder.decode(message.data).includes('"e:read-through"'),
      ),
    )
    expect(shown(workFrames(live.nats, SESSION)).subagents).toEqual([])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

const WOKEN_AGENT = "af439b32268b713ea"
const WOKEN = "claude/work-2.1.311-child-woken.jsonl"
const WOKEN_OWN = `claude/work-2.1.311-child-woken/subagents/agent-${WOKEN_AGENT}.jsonl`

async function wokenConfig(mainBefore: string, ownBefore: string) {
  const second = fixture(WOKEN).findIndex((line) => line.includes(`"${mainBefore}"`))
  const woke = fixture(WOKEN_OWN).findIndex((line) => line.includes(`"${ownBefore}"`))
  const configDir = await claudeConfig(claudeRows((_line, index) => index < second, WOKEN))
  const children = join(configDir, "projects", "-workspace", SESSION, "subagents")
  await mkdir(children, { recursive: true })
  const own = join(children, `agent-${WOKEN_AGENT}.jsonl`)
  await writeFile(
    own,
    claudeRows((_line, index) => index < woke, WOKEN_OWN),
  )
  return { configDir, own, second, woke }
}

function kidStates(nats: FakeNats, kid = "Kid"): string[] {
  const seen: string[] = []
  for (const frame of workFrames(nats, SESSION)) {
    if (frame.kind !== "subagents") continue
    const state = frame.subagents.find(({ title }) => title === kid)?.state ?? ""
    if (state !== seen.at(-1)) seen.push(state)
  }
  return seen
}

test("a Claude Code host shows a subagent that its own background command wakes as running until its next notice", async () => {
  const { configDir, own, second, woke } = await wokenConfig(
    "2026-12-29T05:29:16.146Z",
    "2026-12-29T05:29:14.090Z",
  )
  const live = running(undefined, SESSION, {
    now: () => Date.parse("2026-12-29T05:00:00.000Z"),
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until("the first end", () => kidStates(live.nats).at(-1) === "completed")
    await appendFile(
      own,
      claudeRows((_line, index) => index >= woke, WOKEN_OWN),
    )
    await until("the wake", () => kidStates(live.nats).at(-1) === "running")
    await appendFile(
      join(configDir, "projects", "-workspace", `${SESSION}.jsonl`),
      claudeRows((_line, index) => index >= second, WOKEN),
    )
    await until("the row leaving at the next prompt", () => kidStates(live.nats).length === 5)
    expect(kidStates(live.nats)).toEqual(["", "completed", "running", "completed", ""])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a Claude Code host that starts after a subagent woke sends its list once, after it read the subagent's own transcript", async () => {
  const { configDir } = await wokenConfig("2026-12-29T05:29:16.146Z", "2026-12-29T05:29:16.139Z")
  const live = running(undefined, SESSION, {
    now: () => Date.parse("2026-12-29T05:40:00.000Z"),
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until("the read", () => kidStates(live.nats).length === 2)
    expect(kidStates(live.nats)).toEqual(["", "incomplete"])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a Claude Code host stops each subagent follower when it follows another session or stops", async () => {
  const { configDir } = await wokenConfig("2026-12-29T05:29:16.146Z", "2026-12-29T05:29:14.090Z")
  const opened: string[] = []
  const stopped: string[] = []
  const live = running(undefined, SESSION, {
    followChild: ({ path }) => {
      opened.push(path)
      return { stop: () => void stopped.push(path) }
    },
    now: () => Date.parse("2026-12-29T05:00:00.000Z"),
    transcript: { configDir, sessionId: SESSION },
  })
  const path = join(
    configDir,
    "projects",
    "-workspace",
    SESSION,
    "subagents",
    `agent-${WOKEN_AGENT}.jsonl`,
  )
  try {
    await live.control(SESSION, watchRequest)
    await until("the follower of the listed subagent", () => opened.length === 1)
    expect(opened).toEqual([path])
    expect(stopped).toEqual([])
    live.mod.moveSession(CLEARED)
    await until("the follower's stop on the move", () => stopped.length === 1)
    live.mod.moveSession(SESSION)
    await until("the follower after the move back", () => opened.length === 2)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
  expect(stopped).toEqual([path, path])
})

const NESTED = "claude/work-2.1.310-nested"
const NESTED_AGENTS = ["a1086db7cc924ddaf", "a9fc88c7afdbdae4f"] as const

async function nestedConfig(parentUntil: number, grandchildUntil: number) {
  const configDir = await claudeConfig(
    claudeRows((_line, index) => index < parentUntil, `${NESTED}.jsonl`),
  )
  const children = join(configDir, "projects", "-workspace", SESSION, "subagents")
  await mkdir(children, { recursive: true })
  const own = (agent: string): string => `${NESTED}/subagents/agent-${agent}`
  for (const agent of NESTED_AGENTS) {
    const until = agent === NESTED_AGENTS[1] ? grandchildUntil : Number.POSITIVE_INFINITY
    await writeFile(
      join(children, `agent-${agent}.jsonl`),
      claudeRows((_line, index) => index < until, `${own(agent)}.jsonl`),
    )
    await writeFile(
      join(children, `agent-${agent}.meta.json`),
      readFileSync(join(FIXTURES, `${own(agent)}.meta.json`)),
    )
  }
  return { children, configDir }
}

function nestedStates(nats: FakeNats): string[] {
  const listed = shown(workFrames(nats, SESSION)).subagents ?? []
  return listed.map(({ state, title }) => `${title} ${state}`)
}

test("a Claude Code host lists a subagent's own subagent while it runs, and its end, until its parent leaves", async () => {
  const { children, configDir } = await nestedConfig(8, 1)
  const live = running(undefined, SESSION, {
    now: () => Date.parse("2026-12-19T18:00:00.000Z"),
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until("the subagent's own subagent", () =>
      nestedStates(live.nats).includes("grandchild-g running"),
    )
    expect(nestedStates(live.nats)).toEqual(["child-g running", "grandchild-g running"])
    await appendFile(
      join(children, `agent-${NESTED_AGENTS[1]}.jsonl`),
      claudeRows(
        (_line, index) => index >= 1,
        `${NESTED}/subagents/agent-${NESTED_AGENTS[1]}.jsonl`,
      ),
    )
    await appendFile(
      join(configDir, "projects", "-workspace", `${SESSION}.jsonl`),
      claudeRows((_line, index) => index >= 8, `${NESTED}.jsonl`),
    )
    await until(
      "the child's row leaving at the prompt after its notice",
      () => kidStates(live.nats, "child-g").length === 4,
    )
    expect(kidStates(live.nats, "child-g")).toEqual(["", "running", "completed", ""])
    expect(kidStates(live.nats, "grandchild-g")).toEqual(["", "running", "completed", ""])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a Claude Code host that reads the notice of a subagent's own subagent before the subagent's record lists it as ended", async () => {
  const { configDir } = await nestedConfig(10, Number.POSITIVE_INFINITY)
  const live = running(undefined, SESSION, {
    now: () => Date.parse("2026-12-19T18:00:00.000Z"),
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until(
      "the subagent's own subagent, with its own record read",
      () =>
        shown(workFrames(live.nats, SESSION)).subagents?.find(
          ({ title }) => title === "grandchild-g",
        )?.transcriptCursor,
    )
    expect(nestedStates(live.nats)).toEqual(["child-g completed", "grandchild-g completed"])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

type Row = Record<string, unknown>
const NESTED_NOW = () => Date.parse("2026-12-19T18:00:00.000Z")
const nestedRoot = (configDir: string) =>
  join(configDir, "projects", "-workspace", `${SESSION}.jsonl`)
const rowsOf = (name: string): Row[] => fixture(name).map((line) => JSON.parse(line) as Row)
const iso = (at: number): string => new Date(at).toISOString()

function lines(rows: readonly (Row | undefined)[]): string {
  const kept = rows.map((row) => (row && "sessionId" in row ? { ...row, sessionId: SESSION } : row))
  return `${kept.map((row) => JSON.stringify(row)).join("\n")}\n`
}

function markRow(at: number): Row {
  const row = JSON.parse(fixture(`${NESTED}.jsonl`)[4] ?? "{}")
  row.uuid = "mark"
  row.timestamp = iso(at)
  row.message.id = "msg_mark"
  row.message.content[0].id = "toolu_mark"
  row.message.content[0].input.description = "mark"
  return row
}

test("a Claude Code host shows a subagent's own subagent that its own record wakes as running, also when a copy of its older notice comes later", async () => {
  const { children, configDir } = await nestedConfig(10, 1)
  const root = rowsOf(`${NESTED}.jsonl`)
  const delivered = Date.parse(String(root[13]?.["timestamp"]))
  const wake = rowsOf(WOKEN_OWN).find(({ timestamp }) => timestamp === "2026-12-29T05:29:14.090Z")
  const live = running(undefined, SESSION, {
    now: NESTED_NOW,
    transcript: { configDir, sessionId: SESSION },
  })
  const grandchild = () =>
    shown(workFrames(live.nats, SESSION)).subagents?.find(({ title }) => title === "grandchild-g")
  try {
    await live.control(SESSION, watchRequest)
    await until(
      "the ended subagent with its record",
      () => grandchild()?.state === "completed" && grandchild()?.transcriptCursor,
    )
    const woken = { ...wake, agentId: NESTED_AGENTS[1], timestamp: iso(delivered - 1) }
    await appendFile(join(children, `agent-${NESTED_AGENTS[1]}.jsonl`), lines([woken]))
    await until("the wake from its own record", () => grandchild()?.state === "running")
    const copy = { ...root[9], operation: "remove", timestamp: iso(delivered) }
    await appendFile(nestedRoot(configDir), lines([copy, markRow(delivered + 1)]))
    await until("the mark after the copy", () => nestedStates(live.nats).includes("mark running"))
    expect(grandchild()?.state).toBe("running")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

async function afterParentLeft(cold: boolean): Promise<string[]> {
  const { configDir } = await nestedConfig(8, 1)
  const root = rowsOf(`${NESTED}.jsonl`)
  const left = Date.parse(String(root[11]?.["timestamp"]))
  const prompt = { ...root[2], message: { content: "Go on.", role: "user" }, uuid: "next-turn" }
  const next = { ...prompt, timestamp: iso(left + 1) }
  const suffix = lines([root[8], root[10], root[11], next, markRow(left + 2)])
  if (cold) await appendFile(nestedRoot(configDir), suffix)
  const live = running(undefined, SESSION, {
    now: NESTED_NOW,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    if (!cold) {
      await until("the subagent's own subagent", () =>
        nestedStates(live.nats).includes("grandchild-g running"),
      )
      await appendFile(nestedRoot(configDir), suffix)
    }
    await until("the mark", () => nestedStates(live.nats).includes("mark running"))
    return nestedStates(live.nats)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
}

test("a Claude Code host read live or cold shows the same list after the parent of a subagent's own subagent left it", async () => {
  const warm = await afterParentLeft(false)
  expect(warm).toEqual(["mark running"])
  expect(await afterParentLeft(true)).toEqual(warm)
})

test.each([
  ["only its task id", false],
  ["its tool use id", true],
])(
  "a Claude Code host ends a subagent's own subagent whose notice, with %s, it read before the launch",
  async (_words, useId) => {
    const { children, configDir } = await nestedConfig(10, 1)
    const root = rowsOf(`${NESTED}.jsonl`)
    const notice = String(root[9]?.["content"])
    const kept = notice.split("\n").filter((line) => useId || !line.startsWith("<tool-use-id>"))
    await writeFile(
      nestedRoot(configDir),
      lines([...root.slice(0, 9), { ...root[9], content: kept.join("\n") }]),
    )
    const caughtUp = spyOn(ClaudeWork.prototype, "historyRead")
    let feed: ((row: Row) => void) | undefined
    const live = running(undefined, SESSION, {
      followChild: ({ path, row }) => {
        if (path === join(children, `agent-${NESTED_AGENTS[0]}.jsonl`)) feed = row
        return { stop: () => undefined }
      },
      now: NESTED_NOW,
      transcript: { configDir, sessionId: SESSION },
    })
    try {
      await live.control(SESSION, watchRequest)
      await until("the read of the history", () => caughtUp.mock.calls.length === 1)
      const read = await until("the follower of the subagent's record", () => feed)
      for (const row of rowsOf(`${NESTED}/subagents/agent-${NESTED_AGENTS[0]}.jsonl`)) read(row)
      await until("the ended subagent's own subagent", () =>
        nestedStates(live.nats).includes("grandchild-g completed"),
      )
    } finally {
      caughtUp.mockRestore()
      live.runner.stop()
      live.mod.close()
    }
  },
)

const CHILD_TASKS = "claude/work-2.1.311-child-tasks.jsonl"
const CHILD_TASKS_AGENT = "a4f1b70b257f4214a"
const CHILD_TASKS_OWN = `claude/work-2.1.311-child-tasks/subagents/agent-${CHILD_TASKS_AGENT}`

test.each([1, 600])(
  "a Claude Code host that starts %i turns after a subagent changed the to-do list sends the list with that change, and no list without it",
  async (turns) => {
    const [, , first] = fixture(CHILD_TASKS)
    const laterTurns = Array.from({ length: turns }, (_, index) =>
      JSON.stringify({
        ...JSON.parse(first ?? "{}"),
        message: { content: "Go on.", role: "user" },
        sessionId: SESSION,
        timestamp: `2026-12-28T23:40:00.${String(index).padStart(3, "0")}Z`,
        uuid: `next-turn-${index}`,
      }),
    ).join("\n")
    const sessionRows = claudeRows((line) => !line.includes("toolu_msg_010_0"), CHILD_TASKS)
    const configDir = await claudeConfig(`${sessionRows}${laterTurns}\n`)
    const children = join(configDir, "projects", "-workspace", SESSION, "subagents")
    await mkdir(children, { recursive: true })
    await writeFile(
      join(children, `agent-${CHILD_TASKS_AGENT}.jsonl`),
      claudeRows(() => true, `${CHILD_TASKS_OWN}.jsonl`),
    )
    await writeFile(
      join(children, `agent-${CHILD_TASKS_AGENT}.meta.json`),
      readFileSync(join(FIXTURES, `${CHILD_TASKS_OWN}.meta.json`)),
    )
    const changed: AgentStreamPlanEntry[] = [
      { content: "Read the notes", status: "completed" },
      { content: "Count the lines", status: "pending" },
      { content: "Write the summary", status: "pending" },
    ]
    const live = running(undefined, SESSION, {
      now: () => Date.parse("2026-12-28T23:50:00.000Z"),
      transcript: { configDir, sessionId: SESSION },
    })
    try {
      await live.control(SESSION, watchRequest)
      await until(
        "the list with the subagent's changes",
        () =>
          JSON.stringify(shown(workFrames(live.nats, SESSION)).plan) === JSON.stringify(changed),
      )
      const lists = workFrames(live.nats, SESSION).flatMap((frame) =>
        frame.kind === "plan" && frame.entries.length > 0 ? [frame.entries] : [],
      )
      expect(lists).toEqual([changed])
    } finally {
      live.runner.stop()
      live.mod.close()
    }
  },
)

test("a Claude Code host that moves to another session while a subagent's first read is pending sends only the empty list", async () => {
  const { configDir } = await wokenConfig("2026-12-29T05:29:16.146Z", "2026-12-29T05:29:16.139Z")
  const releases: (() => void)[] = []
  const live = running(undefined, SESSION, {
    followChild: ({ hold }) => {
      const release = hold()
      releases.push(release)
      return { stop: release }
    },
    followsSessionId: false,
    now: () => Date.parse("2026-12-29T05:00:00.000Z"),
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until("the pending first read of the listed subagent", () => releases.length === 1)
    await new Promise(setImmediate)
    live.mod.moveSession(CLEARED)
    const lists = live
      .frames(SESSION)
      .flatMap((frame) =>
        frame.kind === "subagents" ? [frame.subagents.map(({ state }) => state)] : [],
      )
    expect(lists.flat()).toEqual([])
  } finally {
    for (const release of releases) release()
    live.runner.stop()
    live.mod.close()
  }
})

test("a Claude Code host that reads its transcript while a viewer watches sends each list once, as it stands after the read", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const live = running(undefined, SESSION, {
    now: () => BEFORE_ROWS,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until("the lists before the read", () => shown(workFrames(live.nats, SESSION)).subagents)
    const watched = live.nats.published.length - 1
    const transcript = join(project, `${SESSION}.jsonl`)
    await writeFile(`${transcript}.whole`, claudeRows())
    await rename(`${transcript}.whole`, transcript)
    await until(
      "the to-do list after the read",
      () =>
        JSON.stringify(shown(workFrames(live.nats, SESSION, watched)).plan) ===
        JSON.stringify(FINISHED_PLAN),
    )
    await live.control(SESSION, replayRequest, "_INBOX.read")
    await until("the replay after the read", () => live.answered("_INBOX.read"))
    const read = workBeforeReply(live.nats, SESSION, "_INBOX.read", watched)
    const after = shown(workAfterReply(live.nats, SESSION, "_INBOX.read"))
    expect(after.subagents?.map(({ id, state }) => [id, state])).toEqual([
      ["toolu_msg_007_1", "completed"],
    ])
    expect(read.map(({ kind, kept }) => [kind, kept])).toEqual([
      ["plan", true],
      ["subagents", true],
    ])
    expect(shown(read)).toEqual(after)
    const empty = workFrames(live.nats, SESSION, -1, watched + 1)
    expect(empty.map(({ kept }) => kept)).toEqual(empty.map(() => undefined))
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a watched Claude Code fork states its sources before publishing the to-do list copied from its parent", async () => {
  const configDir = await claudeConfig("")
  const project = join(configDir, "projects", "-workspace")
  const parent = CLEARED
  const parentRows = fixture("claude/work-2.1.311-todowrite.jsonl").map((line) => ({
    ...JSON.parse(line),
    sessionId: parent,
  }))
  await writeFile(
    join(project, `${parent}.jsonl`),
    `${parentRows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const discovered = Promise.withResolvers<string>()
  let sources: TranscriptSources = UNKNOWN_TRANSCRIPT_SOURCES
  const live = running(undefined, SESSION, {
    now: () => BEFORE_ROWS,
    transcript: { configDir, discover: () => discovered.promise, sessionId: SESSION },
    transcriptSources: () => sources,
  })
  try {
    await live.control(SESSION, watchRequest)
    await until("the empty to-do list before the fork is read", () =>
      live.frames(SESSION).some((frame) => frame.kind === "plan" && frame.entries.length === 0),
    )
    const before = live.frames(SESSION).length
    const path = join(project, `${SESSION}.jsonl`)
    const copy = parentRows.map((row) => ({
      ...row,
      forkedFrom: { sessionId: parent },
      sessionId: SESSION,
    }))
    await writeFile(path, `${copy.map((row) => JSON.stringify(row)).join("\n")}\n`)
    sources = { kind: "sessions", sessions: [parent] }
    discovered.resolve(path)
    await until("the parent's to-do list in the fork", () =>
      live.frames(SESSION).some((frame) => frame.kind === "plan" && frame.entries.length > 0),
    )
    const frames = live.frames(SESSION).slice(before)
    const planAt = frames.findIndex((frame) => frame.kind === "plan" && frame.entries.length > 0)
    const stateAt = frames.findIndex(
      (frame) =>
        frame.kind !== "plan" &&
        frame.kind !== "subagents" &&
        "transcriptSources" in frame &&
        Bun.deepEquals(frame.transcriptSources, sources),
    )
    expect(planAt).toBeGreaterThanOrEqual(0)
    expect(stateAt).toBeGreaterThanOrEqual(0)
    expect(stateAt).toBeLessThan(planAt)
    const plan = frames[planAt]
    if (plan?.kind !== "plan") throw new Error("the fork sent no copied plan")
    expect(plan.entries).toEqual(FINISHED_PLAN)
    expect(plan.transcriptSources).toEqual(sources)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

function heldDiscovery() {
  const rowsMayBeRead = Promise.withResolvers<void>()
  const discover: typeof waitForTranscript = async (...args) => {
    await rowsMayBeRead.promise
    return waitForTranscript(...args)
  }
  return { discover, release: () => rowsMayBeRead.resolve() }
}

async function expectTaskChanges(early: boolean): Promise<void> {
  const configDir = await claudeConfig(claudeRows())
  const { discover, release } = heldDiscovery()
  if (!early) release()
  const live = running(undefined, SESSION, {
    now: () => BEFORE_ROWS,
    transcript: { configDir, discover, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.tasks")
    const answered = until("the replay", () => live.answered("_INBOX.tasks"))
    if (early) {
      await Promise.race([answered, span(250, "an answer that waits for no row of the transcript")])
      release()
    }
    const answer = (await answered) as AgentStreamReplay
    const changes = answer.frames.flatMap((frame) =>
      frame.kind === "tool-result" &&
      (frame.result.toolName === "TaskCreate" || frame.result.toolName === "TaskUpdate")
        ? [
            [
              frame.result.toolCallId,
              frame.result.view?.kind === "plan" ? frame.result.view.changes : undefined,
            ],
          ]
        : [],
    )
    expect(changes).toEqual([
      ["toolu_msg_001_1", [{ content: "Write the summary", to: "pending" }]],
      ["toolu_msg_002_1", [{ content: "Write the summary", from: "pending", to: "blocked" }]],
      [
        "toolu_msg_007_0",
        [
          { content: "Read the notes", from: "in_progress", to: "completed" },
          { content: "Write the summary", from: "blocked", to: "pending" },
        ],
      ],
      ["toolu_msg_015_0", [{ content: "Drop this one", from: "pending" }]],
      ["toolu_msg_019_1", [{ content: "Write the summary", from: "pending", to: "in_progress" }]],
      ["toolu_msg_020_1", [{ content: "Write the summary", from: "in_progress", to: "completed" }]],
    ])
    const listed = answer.frames.find(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "toolu_msg_009_0",
    )
    expect(listed?.kind === "tool-result" && listed.result.view).toMatchObject({ kind: "plan" })
    expect(listed?.kind === "tool-result" && listed.result.view).not.toHaveProperty("changes")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
}

test("each Claude Code TaskCreate and TaskUpdate result of a recorded session carries its change to the list", () =>
  expectTaskChanges(false))

test("a viewer who attaches before the plugin has read the transcript's rows gets each task result with its change to the list", () =>
  expectTaskChanges(true))

test("a step that arrives while a viewer waits for the first read, at the time of an older prompt, keeps that prompt in the answer", async () => {
  const at = BEFORE_ROWS
  const row = (uuid: string, parentUuid: string | null, type: "user" | "assistant") =>
    JSON.stringify({
      message:
        type === "user"
          ? { content: uuid, role: type }
          : { content: [{ text: uuid, type: "text" }], id: `msg_${uuid}`, role: type },
      parentUuid,
      sessionId: SESSION,
      timestamp: new Date(at).toISOString(),
      type,
      uuid,
    })
  const configDir = await claudeConfig(
    `${[row("asked", null, "user"), row("said", "asked", "assistant"), row("prior", "said", "user")].join("\n")}\n`,
  )
  const { discover, release } = heldDiscovery()
  const live = running(undefined, SESSION, {
    now: () => at + 1_000,
    transcript: { configDir, discover, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.step")
    const answered = until("the replay", () => live.answered("_INBOX.step"))
    await Promise.race([
      answered,
      span(250, "a step after the rows of the transcript are restored"),
    ])
    live.mod.push(
      { kind: "turn-start", turnId: "turn" },
      {
        at,
        done: true,
        index: 0,
        kind: "step",
        model: "claude-opus-5-5",
        parts: [{ text: "A new answer.", type: "text" }],
        turnId: "turn",
      },
    )
    await until("the step", () => conversationFrames(live.frames(SESSION)).length > 0)
    release()
    await answered
    await live.control(SESSION, replayRequest, "_INBOX.again")
    const again = await until("the next replay", () => live.answered("_INBOX.again"))
    expect(conversationFrames(again.frames).map(({ message }) => message.id)).toContain("u:prior")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a viewer of a session without a transcript gets its answer before one whose transcript is not read yet", async () => {
  const held = heldDiscovery()
  const unread = running(undefined, SESSION, {
    now: () => BEFORE_ROWS,
    transcript: {
      configDir: await claudeConfig(claudeRows()),
      discover: held.discover,
      sessionId: SESSION,
    },
  })
  const fresh = running(undefined, SESSION, {
    now: () => BEFORE_ROWS,
    transcript: { configDir: temp(), sessionId: SESSION },
  })
  try {
    await unread.control(SESSION, watchRequest)
    await unread.control(SESSION, replayRequest, "_INBOX.first")
    await span(250, "a head start for the session whose transcript is not read yet")
    await fresh.control(SESSION, watchRequest)
    await fresh.control(SESSION, replayRequest, "_INBOX.first")
    await until("the answer without a transcript", () => fresh.answered("_INBOX.first"))
    expect(unread.answered("_INBOX.first")).toBeUndefined()
  } finally {
    for (const live of [unread, fresh]) {
      live.runner.stop()
      live.mod.close()
    }
    held.release()
  }
})

test("the second in which an answer waits for the first read counts from the viewer's first request", async () => {
  const held = heldDiscovery()
  const session = async () =>
    running(undefined, SESSION, {
      now: () => BEFORE_ROWS,
      transcript: {
        configDir: await claudeConfig(claudeRows()),
        discover: held.discover,
        sessionId: SESSION,
      },
    })
  const watched = await session()
  const opened = await session()
  try {
    await watched.control(SESSION, watchRequest)
    await span(1_000, "the whole wait of the session that is watched already")
    await opened.control(SESSION, watchRequest)
    await opened.control(SESSION, replayRequest, "_INBOX.first")
    await span(250, "a head start for the session that is opened now")
    await watched.control(SESSION, replayRequest, "_INBOX.first")
    await until("the answer of the watched session", () => watched.answered("_INBOX.first"))
    expect(opened.answered("_INBOX.first")).toBeUndefined()
  } finally {
    for (const live of [watched, opened]) {
      live.runner.stop()
      live.mod.close()
    }
    held.release()
  }
})

const AGENT_CHILD = (id: string, title: string, state: string, agent: string) => ({
  children: [{ agent, id, seq: expect.any(Number), state, title }],
  kind: "subagent",
})

const ENDED_AGENT_CALLS = {
  toolu_msg_003_0: AGENT_CHILD(
    "toolu_msg_003_0",
    "Count the notes",
    "completed",
    "general-purpose",
  ),
  toolu_msg_010_0: AGENT_CHILD("toolu_msg_010_0", "Use a missing agent", "failed", "no-such-agent"),
  toolu_msg_011_1: AGENT_CHILD("toolu_msg_011_1", "Long check", "incomplete", "general-purpose"),
}

function agentResults(frames: readonly AgentStreamFrame[]): Record<string, unknown> {
  return Object.fromEntries(
    frames.flatMap((frame) =>
      frame.kind === "tool-result" && frame.result.toolName === "Agent"
        ? [[frame.result.toolCallId, frame.result.view ?? "no view"]]
        : [],
    ),
  )
}

test("each Claude Code subagent of a recorded session names the Agent call that started it, and that call's result names the subagent as it ended", async () => {
  const configDir = await claudeConfig(claudeRows())
  const live = running(undefined, SESSION, {
    now: () => BEFORE_ROWS,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await until(
      "the subagent whose end started the last turn",
      () =>
        JSON.stringify(
          shown(workFrames(live.nats, SESSION)).subagents?.map(({ state }) => state),
        ) === JSON.stringify(["completed"]),
    )
    const named = workFrames(live.nats, SESSION).flatMap((frame) =>
      frame.kind === "subagents" ? frame.subagents : [],
    )
    expect(named.map(({ id, toolCallId }) => [id, toolCallId])).toContainEqual([
      "toolu_msg_007_1",
      "toolu_msg_007_1",
    ])
    expect(named.filter(({ id, toolCallId }) => toolCallId !== id)).toEqual([])
    await live.control(SESSION, replayRequest, "_INBOX.children")
    const answer = (await until("the replay", () =>
      live.answered("_INBOX.children"),
    )) as AgentStreamReplay
    expect(agentResults(answer.frames)).toEqual(ENDED_AGENT_CALLS)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

const CODEX_SESSION = "codex-work"

function childRollouts(dir: string): ReadonlyMap<string, readonly string[]> {
  return new Map(
    readdirSync(join(FIXTURES, "codex", dir)).map((name) => [
      name.slice(0, -".jsonl".length),
      fixture(`codex/${dir}/${name}`),
    ]),
  )
}

function childDay(codexHome: string | undefined): string {
  return join(codexHome ?? "", "sessions", "2026", "12", "28")
}

function childPath(codexHome: string | undefined, id: string): string {
  return join(childDay(codexHome), `rollout-2026-12-28T00-00-00-${id}.jsonl`)
}

async function codexRollout(
  lines: readonly string[],
  children?: ReadonlyMap<string, readonly string[]>,
): Promise<{ codexHome?: string; inboxDirectory: string; path: string }> {
  const directory = temp()
  const path = join(directory, "rollout.jsonl")
  const inboxDirectory = join(directory, "inbox")
  await mkdir(inboxDirectory)
  await writeFile(path, `${lines.join("\n")}\n`)
  if (children === undefined) return { inboxDirectory, path }
  const codexHome = join(directory, "home")
  await mkdir(childDay(codexHome), { recursive: true })
  for (const [id, body] of children)
    await writeFile(childPath(codexHome, id), `${body.join("\n")}\n`)
  return { codexHome, inboxDirectory, path }
}

test("a Codex session sends the work its rollout records, and both frames again after each replay", async () => {
  const lines = fixture("codex/work-0.174.0-collaboration.jsonl")
  for (const [now, state, kept] of [
    [BEFORE_ROWS, "completed", lines],
    [AFTER_ROWS, "incomplete", lines.filter((line) => !line.includes('"kind":"completed"'))],
  ] as const) {
    const { inboxDirectory, path } = await codexRollout(kept)
    const nats = new FakeNats()
    const warnings: string[] = []
    const warn = (text: string): void => void warnings.push(text)
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      connection: nats,
      now: () => now,
      sessionId: CODEX_SESSION,
      warn,
    })
    const follower = followRollout({ inboxDirectory, path, pollMs: 20, stream, warn })
    try {
      await follower.read()
      nats.emit(
        agentStreamControlSubject(CODEX_SESSION),
        JSON.stringify(replayRequest),
        "_INBOX.codex",
      )
      await until("the Codex replay", () => nats.repliesOn("_INBOX.codex")[0])
      const after = workAfterReply(nats, CODEX_SESSION, "_INBOX.codex")
      expect(after.map(({ kind }) => kind)).toEqual(["plan", "subagents"])
      expect(shown(after)).toEqual({
        plan: FINISHED_PLAN,
        subagents: [
          {
            id: "01a2be8c-3403-70a3-985b-6200990553ea",
            startedAt: 1_798_493_189_132,
            state,
            title: "notes_checker",
            toolCallId: "spawn_1",
            ...(state === "completed" && { endedAt: 1_798_493_189_484 }),
          },
        ],
      })
      expect(warnings.filter((warning) => warning.includes("work event"))).toEqual([])
    } finally {
      follower.stop()
      stream.stop()
      await nats.close()
    }
  }
})

test("a subagent that a Codex script started is named by the result of its own call, with the state it is in", async () => {
  const started = "exec-25f44c0e-9c64-4a36-8943-e4cd02c99e3a"
  const lines = fixture("codex/work-0.174.0-code-mode.jsonl")
  const { inboxDirectory, path } = await codexRollout(lines)
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    connection: nats,
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
    warn: () => {},
  })
  const follower = followRollout({ inboxDirectory, path, pollMs: 20, stream, warn: () => {} })
  try {
    nats.emit(agentStreamControlSubject(CODEX_SESSION), JSON.stringify(watchRequest))
    await follower.read()
    nats.emit(
      agentStreamControlSubject(CODEX_SESSION),
      JSON.stringify(replayRequest),
      "_INBOX.script",
    )
    const answer = await until("the replay", () =>
      nats.published
        .filter(({ subject }) => subject === "_INBOX.script")
        .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamReplay)
        .at(-1),
    )
    const views = answer.frames.flatMap((frame) =>
      frame.kind === "tool-result" && frame.result.toolCallId === started
        ? [frame.result.view]
        : [],
    )
    expect(views).toEqual([
      {
        children: [
          {
            id: "01a2be8e-d4f9-78c3-b3e0-0cbf095a7ef2",
            seq: expect.any(Number),
            state: "running",
            title: "code_child",
          },
        ],
        kind: "subagent",
      },
    ])
  } finally {
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

test("a Codex session drops its work when it follows another rollout, one not yet written, or binds another session", async () => {
  const first = await codexRollout(fixture("codex/work-0.174.0-collaboration.jsonl"))
  const second = await codexRollout(["{}"])
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    connection: nats,
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
  })
  let follower = followRollout({ ...first, pollMs: 20, stream, warn: () => {} })
  const watch = async (session: string): Promise<void> => {
    nats.emit(agentStreamControlSubject(session), JSON.stringify(watchRequest))
    await until(`a viewer watches ${session}`, () =>
      workFrames(nats, session).some(({ kind }) => kind === "subagents"),
    )
  }
  try {
    await follower.read()
    await watch(CODEX_SESSION)
    expect(shown(workFrames(nats, CODEX_SESSION)).plan).toEqual(FINISHED_PLAN)

    follower.stop()
    follower = followRollout({ ...second, pollMs: 20, stream, warn: () => {} })
    await follower.read()
    expect(shown(workFrames(nats, CODEX_SESSION))).toEqual({ plan: [], subagents: [] })

    follower.stop()
    follower = followRollout({ ...first, pollMs: 20, stream, warn: () => {} })
    await follower.read()
    expect(shown(workFrames(nats, CODEX_SESSION)).plan).toEqual(FINISHED_PLAN)

    follower.stop()
    const unwritten = join(temp(), "rollout.jsonl")
    follower = followRollout({ ...second, path: unwritten, pollMs: 20, stream, warn: () => {} })
    await until(
      "the lists dropped for a rollout not yet written",
      () =>
        JSON.stringify(shown(workFrames(nats, CODEX_SESSION))) ===
        JSON.stringify({ plan: [], subagents: [] }),
    )
    stream.rebind(`${CODEX_SESSION}-moved`)
    await watch(`${CODEX_SESSION}-moved`)
    expect(shown(workFrames(nats, `${CODEX_SESSION}-moved`))).toEqual({ plan: [], subagents: [] })
  } finally {
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

function rowsShown(frames: readonly AgentStreamFrame[]): unknown[] {
  return frames.flatMap((frame): unknown[] =>
    frame.kind === "message" ? [frame.message] : frame.kind === "tool-result" ? [frame.result] : [],
  )
}

async function codexRows(lines: readonly string[]): Promise<{ live: unknown[]; paged: unknown[] }> {
  const padding = Array.from({ length: 220 }, (_, index) =>
    JSON.stringify({
      timestamp: new Date(AFTER_ROWS + index).toISOString(),
      type: "response_item",
      payload: {
        type: "message",
        role: "assistant",
        id: `padding-${index}`,
        content: [{ type: "output_text", text: `Padding ${index}` }],
      },
    }),
  )
  const rollout = await codexRollout([...lines, ...padding])
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    connection: nats,
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
  })
  let follower: TranscriptFollower | undefined
  let asked = 0
  const ask = async <T>(body: object): Promise<T> => {
    asked += 1
    const reply = `_INBOX.rows-${asked}`
    nats.emit(agentStreamControlSubject(CODEX_SESSION), JSON.stringify(body), reply)
    return JSON.parse(await until(`the answer on ${reply}`, () => nats.repliesOn(reply)[0]))
  }
  try {
    nats.emit(agentStreamControlSubject(CODEX_SESSION), JSON.stringify(watchRequest))
    await until("a viewer watches", () => workFrames(nats, CODEX_SESSION).length > 0)
    follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
    await follower.read()
    const live = rowsShown(
      nats.published
        .filter((message) => message.subject === agentStreamFramesSubject(CODEX_SESSION))
        .map((message) => JSON.parse(decoder.decode(message.data)) as AgentStreamFrame),
    )
    const replay = await ask<AgentStreamReplay>(replayRequest)
    const pages: AgentStreamHistoryPage[] = []
    for (let cursor = replay.earlier; typeof cursor === "string"; cursor = pages.at(-1)?.earlier) {
      pages.push(await ask<AgentStreamHistoryPage>(historyRequest(cursor)))
    }
    const paged = [...pages.toReversed(), replay].flatMap((page) => rowsShown(page.frames))
    return { live, paged }
  } finally {
    follower?.stop()
    stream.stop()
    await nats.close()
  }
}

test("a Codex rollout's subagent records draw no row, live or in a page, and only end the call they name", async () => {
  const lines = fixture("codex/work-0.174.0-collaboration.jsonl")
  const record = /"type":"(CollabAgentToolCall|SubAgentActivity)"/
  expect(lines.filter((line) => record.test(line))).toHaveLength(3)
  const withRecords = await codexRows(lines)
  const withoutRecords = await codexRows(lines.filter((line) => !record.test(line)))
  expect(withRecords.live.map(rowWithoutToolFields)).toEqual(
    withoutRecords.live.map(rowWithoutToolFields),
  )
  expect(withRecords.paged.map(rowWithoutToolFields)).toEqual(
    withRecords.live.map(rowWithoutToolFields),
  )
  const ended = (rows: readonly unknown[]): unknown =>
    rows.find((row) => (row as { toolCallId?: unknown }).toolCallId === "wait_1")
  expect(ended(withRecords.live)).toMatchObject({ endedAt: 1_798_493_189_488 })
  expect(ended(withoutRecords.live)).not.toHaveProperty("endedAt", 1_798_493_189_488)
})

test("a subagent record among a turn's opening rows changes no row", async () => {
  const stamp = (ms: number): string => new Date(BEFORE_ROWS + ms).toISOString()
  const lines = [
    {
      payload: { turn_id: "turn-1", type: "task_started" },
      timestamp: stamp(1),
      type: "event_msg",
    },
    {
      payload: {
        content: [{ text: "Keep notes in /srv/fixture-repo/notes.txt.", type: "input_text" }],
        id: "instructions",
        role: "developer",
        type: "message",
      },
      timestamp: stamp(2),
      type: "response_item",
    },
    {
      payload: {
        item: {
          agent_path: "/root/child",
          agent_thread_id: "child",
          kind: "started",
          type: "SubAgentActivity",
        },
        type: "item_completed",
      },
      timestamp: stamp(3),
      type: "event_msg",
    },
    {
      payload: { cwd: "/srv/fixture-repo", model: "fixture-model" },
      timestamp: stamp(4),
      type: "turn_context",
    },
    {
      payload: {
        content: [{ text: "Done.", type: "output_text" }],
        id: "reply",
        role: "assistant",
        type: "message",
      },
      timestamp: stamp(5),
      type: "response_item",
    },
  ].map((line) => JSON.stringify(line))
  const withRecord = await codexRows(lines)
  const withoutRecord = await codexRows(lines.filter((line) => !line.includes("SubAgentActivity")))
  expect(JSON.stringify(withoutRecord.live)).not.toContain("/srv/fixture-repo")
  expect(withRecord.live).toEqual(withoutRecord.live)
  expect(withRecord.paged).toEqual(withRecord.live)
})

test("a Codex host that stops, or that binds another session, sends each subagent still running as incomplete", async () => {
  const lines = fixture("codex/work-0.174.0-collaboration.jsonl").filter(
    (line) => !line.includes('"kind":"completed"'),
  )
  const rollout = await codexRollout(lines)
  for (const how of ["stops", "binds another session"]) {
    const nats = new FakeNats()
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      connection: nats,
      now: () => BEFORE_ROWS,
      sessionId: CODEX_SESSION,
    })
    const follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
    try {
      nats.emit(agentStreamControlSubject(CODEX_SESSION), JSON.stringify(watchRequest))
      await follower.read()
      await until(
        "the running Codex subagent",
        () => shown(workFrames(nats, CODEX_SESSION)).subagents?.[0]?.state === "running",
      )
      if (how === "stops") stream.stop()
      else stream.rebind(`${CODEX_SESSION}-moved`)
      expect(shown(workFrames(nats, CODEX_SESSION)).subagents).toEqual([
        {
          endedAt: BEFORE_ROWS,
          id: "01a2be8c-3403-70a3-985b-6200990553ea",
          startedAt: 1_798_493_189_132,
          state: "incomplete",
          title: "notes_checker",
          toolCallId: "spawn_1",
        },
      ])
    } finally {
      follower.stop()
      stream.stop()
      await nats.close()
    }
  }
})

const MANY_TURNS = "codex/work-0.174.0-many-turns.jsonl"

async function watchedCodex(nats: FakeNats): Promise<number> {
  nats.emit(agentStreamControlSubject(CODEX_SESSION), JSON.stringify(watchRequest))
  await until("the lists before the read", () => shown(workFrames(nats, CODEX_SESSION)).subagents)
  expect(shown(workFrames(nats, CODEX_SESSION))).toEqual({ plan: [], subagents: [] })
  return nats.published.length - 1
}

test("a Codex host that reads its rollout while a viewer watches sends each list once, as it stands after the read", async () => {
  const rollout = await codexRollout(fixture(MANY_TURNS))
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    connection: nats,
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
  })
  const watched = await watchedCodex(nats)
  const follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
  try {
    await follower.read()
    nats.emit(
      agentStreamControlSubject(CODEX_SESSION),
      JSON.stringify(replayRequest),
      "_INBOX.read",
    )
    await until("the replay after the read", () => nats.repliesOn("_INBOX.read")[0])
    const read = workBeforeReply(nats, CODEX_SESSION, "_INBOX.read", watched)
    const after = shown(workAfterReply(nats, CODEX_SESSION, "_INBOX.read"))
    expect(after.subagents?.map(({ state, title }) => [title, state])).toEqual([
      ["checker_2_a", "completed"],
      ["checker_2_b", "completed"],
    ])
    expect(read.map(({ kind, kept }) => [kind, kept])).toEqual([["subagents", true]])
    expect(shown(read).subagents).toEqual(after.subagents)
  } finally {
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

test("a watched Codex fork states its sources before publishing the to-do list copied from its parent", async () => {
  const planRows = fixture("codex/work-0.174.0-collaboration.jsonl").filter((line) => {
    const row = JSON.parse(line)
    return row.type === "response_item" && row.payload?.name === "update_plan"
  })
  const first = await codexRollout(
    planRows.slice(0, 1).map((line) => {
      const row = JSON.parse(line)
      row.payload.arguments = JSON.stringify({
        plan: [{ step: "Private parent work", status: "in_progress" }],
      })
      return JSON.stringify(row)
    }),
  )
  const fork = await codexRollout([
    JSON.stringify({
      type: "session_meta",
      payload: { forked_from_id: "parent-thread", id: "fork-thread" },
    }),
    ...planRows,
  ])
  const nats = new FakeNats()
  let sources: TranscriptSources = { kind: "none" }
  const stream = startCodexAgentStream({
    connection: nats,
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
    transcriptSources: () => sources,
  })
  let follower = followRollout({ ...first, pollMs: 20, stream, warn: () => {} })
  const frames = () =>
    nats.published
      .filter(({ subject }) => subject === agentStreamFramesSubject(CODEX_SESSION))
      .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame)
  try {
    await follower.read()
    nats.emit(agentStreamControlSubject(CODEX_SESSION), JSON.stringify(watchRequest))
    await until("the parent's to-do list before the fork", () =>
      frames().some((frame) => frame.kind === "plan" && frame.entries.length > 0),
    )
    follower.stop()
    const before = frames().length
    sources = { kind: "sessions", sessions: ["parent-thread"] }
    follower = followRollout({ ...fork, pollMs: 20, stream, warn: () => {} })
    await follower.read()
    const copied = frames().slice(before)
    const planAt = copied.findIndex(
      (frame) =>
        frame.kind === "plan" &&
        frame.entries.length > 0 &&
        frame.entries.every(({ status }) => status === "completed"),
    )
    const stateAt = copied.findIndex(
      (frame) =>
        frame.kind !== "plan" &&
        frame.kind !== "subagents" &&
        "transcriptSources" in frame &&
        Bun.deepEquals(frame.transcriptSources, sources),
    )
    expect(planAt).toBeGreaterThanOrEqual(0)
    expect(stateAt).toBeGreaterThanOrEqual(0)
    expect(stateAt).toBeLessThan(planAt)
    const plan = copied[planAt]
    if (plan?.kind !== "plan") throw new Error("the fork sent no copied plan")
    expect(plan.entries).toEqual(FINISHED_PLAN)
    expect(plan.transcriptSources).toEqual(sources)
    for (const frame of copied) {
      if (frame.kind === "plan") {
        expect(frame.entries.map(({ content }) => content)).not.toContain("Private parent work")
      }
    }
  } finally {
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

test("a Codex host whose first read fails, stops or moves half-way sends the lists it knows then", async () => {
  const rollout = await codexRollout(fixture(MANY_TURNS))
  const other = await codexRollout(fixture(MANY_TURNS))
  const moved = `${CODEX_SESSION}-moved`
  const a = ["checker_1_a", "completed"]
  const turnTwo = [
    ["checker_2_a", "completed"],
    ["checker_2_b", "completed"],
  ]
  for (const [how, at, session, known] of [
    ["fails", 3, CODEX_SESSION, [a]],
    ["stops", 3, CODEX_SESSION, [a, ["checker_1_b", "running"]]],
    ["host stops", 4, CODEX_SESSION, [a, ["checker_1_b", "incomplete"]]],
    ["moves", 3, moved, []],
    ["follows another rollout", 1, CODEX_SESSION, turnTwo],
  ] as const) {
    const nats = new FakeNats()
    const warnings: string[] = []
    const stream = startCodexAgentStream({
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      connection: nats,
      now: () => BEFORE_ROWS,
      sessionId: CODEX_SESSION,
    })
    const watched = await watchedCodex(nats)
    let activities = 0
    let next: TranscriptFollower | undefined
    const follower: TranscriptFollower = followRollout({
      ...rollout,
      onEvent: (event) => {
        if (event.kind !== "subagent" || event.item.type !== "activity") return
        if (++activities !== at) return
        if (how === "stops") follower.stop()
        else if (how === "follows another rollout") {
          follower.stop()
          next = followRollout({ ...other, pollMs: 20, stream, warn: () => {} })
        } else if (how === "host stops") stream.stop()
        else {
          if (how === "moves") stream.rebind(moved)
          throw new Error("the disk failed")
        }
      },
      pollMs: 20,
      stream,
      warn: (text) => void warnings.push(text),
    })
    try {
      await until(`a read that ${how} half-way`, () => activities >= at)
      if (how === "moves") {
        nats.emit(agentStreamControlSubject(moved), JSON.stringify(watchRequest))
      }
      const after = session === moved ? -1 : watched
      await until(`the lists the read knows when it ${how}`, () =>
        workFrames(nats, session, after).find(({ kind }) => kind === "subagents"),
      )
      await follower.read()
      await next?.read()
      const read = workFrames(nats, session, after)
      expect(read.map(({ kind }) => kind)).toEqual(
        how === "moves" ? ["plan", "subagents"] : ["subagents"],
      )
      expect(shown(read).subagents?.map(({ state, title }) => [title, state])).toEqual(
        known.map((row) => [...row]),
      )
      expect(warnings.some((text) => text.includes("could not read"))).toBe(
        how === "fails" || how === "moves",
      )
    } finally {
      next?.stop()
      follower.stop()
      stream.stop()
      await nats.close()
    }
  }
})

function subagentRows(subagents: AgentStreamSubagentsFrame["subagents"] | undefined): string[] {
  return (subagents ?? []).map(({ endedAt, state, title }) =>
    [title, state, endedAt && new Date(endedAt).toISOString().slice(11, 23)]
      .filter(Boolean)
      .join(" "),
  )
}

const RECORDED_CHILDREN = [
  ["collaboration", ["notes_checker completed 21:26:29.484"]],
  ["multi-agent-v1", ["Russell completed 21:28:18.919"]],
  ["code-mode", ["code_child incomplete 21:29:21.586"]],
  ["failed-child", []],
  ["followup", ["notes_checker completed 23:28:56.383"]],
  ["followup-code-mode", []],
  ["idle-fail", ["notes_checker failed 01:58:20.424"], []],
  ["interrupt", ["notes_checker incomplete 01:58:16.715"], []],
  ["late", ["notes_checker completed 00:12:52.456"]],
  ["multi-agent-v1-close", []],
  ["multi-agent-v1-resume", ["Peirce completed 00:09:57.570"]],
  ["multi-agent-v1-send-input", ["Carson completed 00:55:42.694"]],
  ["many-turns", ["checker_2_a completed 00:25:23.416", "checker_2_b completed 00:25:23.582"]],
] as const

const RECORDED_SOURCES: TranscriptSources = { kind: "sessions", sessions: [CODEX_SESSION] }

test("a recorded Codex session sends each list once after its read and each listed child's first read, live and after a restart", async () => {
  for (const [name, live, restarted = live] of RECORDED_CHILDREN) {
    for (const [now, expected] of [
      [BEFORE_ROWS, live],
      [Date.parse("2026-12-30T00:00:00.000Z"), restarted],
    ] as const) {
      const rollout = await codexRollout(
        fixture(`codex/work-0.174.0-${name}.jsonl`),
        childRollouts(`work-0.174.0-${name}`),
      )
      const opened: string[] = []
      const firstReads: string[] = []
      const nats = new FakeNats()
      const stream = startCodexAgentStream({
        connection: nats,
        followChild: (id, options) => {
          opened.push(id)
          const hold = (): (() => void) => {
            const release = options.hold()
            return () => {
              firstReads.push(id)
              release()
            }
          }
          return followCodexChild(id, { ...options, hold, pollMs: 20 })
        },
        now: () => now,
        sessionId: CODEX_SESSION,
        transcriptSources: () => RECORDED_SOURCES,
      })
      const watched = await watchedCodex(nats)
      const follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
      try {
        await follower.read()
        await until(`each listed child's first read in ${name}`, () =>
          opened.every((id) => firstReads.includes(id)),
        )
        nats.emit(
          agentStreamControlSubject(CODEX_SESSION),
          JSON.stringify(replayRequest),
          "_INBOX.read",
        )
        await until("the replay after the read", () => nats.repliesOn("_INBOX.read")[0])
        const read = workBeforeReply(nats, CODEX_SESSION, "_INBOX.read", watched)
        const kinds = read.map(({ kind }) => kind)
        const rows = shown(read).subagents ?? []
        expect([name, kinds.length]).toEqual([name, new Set(kinds).size])
        expect([name, read.map((frame) => frame.transcriptSources)]).toEqual([
          name,
          read.map(() => RECORDED_SOURCES),
        ])
        expect([name, subagentRows(rows)]).toEqual([name, [...expected]])
        expect([name, opened]).toEqual([name, rows.map(({ id }) => id)])
      } finally {
        follower.stop()
        stream.stop()
        await nats.close()
      }
    }
  }
})

test("a Codex host follows a child's rollout while its row is listed, again when a second task brings the row back, and no more once it stops, follows another rollout or binds another session", async () => {
  const CHILD = "01a2befc-4974-7a41-bbf3-7a2b0c74e4f5"
  const lines = fixture("codex/work-0.174.0-followup.jsonl")
  for (const how of ["stops", "follows another rollout", "binds another session"] as const) {
    const rollout = await codexRollout(lines.slice(0, 28), new Map())
    const opened: string[] = []
    const open = new Set<string>()
    const nats = new FakeNats()
    const stream = startCodexAgentStream({
      connection: nats,
      followChild: (id) => {
        opened.push(id)
        open.add(id)
        return { stop: () => void open.delete(id) }
      },
      now: () => BEFORE_ROWS,
      sessionId: CODEX_SESSION,
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    })
    let follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
    try {
      await follower.read()
      expect([opened, [...open]]).toEqual([[CHILD], [CHILD]])
      await appendFile(rollout.path, `${lines[28]}\n`)
      await follower.read()
      expect([opened, [...open]]).toEqual([[CHILD], []])
      await appendFile(rollout.path, `${lines.slice(29, 33).join("\n")}\n`)
      await follower.read()
      expect([opened, [...open]]).toEqual([[CHILD, CHILD], [CHILD]])
      if (how === "stops") stream.stop()
      else if (how === "binds another session") stream.rebind(`${CODEX_SESSION}-moved`)
      else {
        follower.stop()
        follower = followRollout({
          ...(await codexRollout(["{}"], new Map())),
          pollMs: 20,
          stream,
          warn: () => {},
        })
        await follower.read()
      }
      expect([how, [...open]]).toEqual([how, []])
    } finally {
      follower.stop()
      stream.stop()
      await nats.close()
    }
  }
})

test("a Codex child that fails while the main agent is idle shows failed when its own rollout records it, and the main agent's later notice keeps that end", async () => {
  const CHILD = "01a2bf85-075d-7660-bcd5-a256594513b5"
  const main = fixture("codex/work-0.174.0-idle-fail.jsonl")
  const child = fixture(`codex/work-0.174.0-idle-fail/${CHILD}.jsonl`)
  const rollout = await codexRollout(main.slice(0, 10), new Map([[CHILD, child.slice(0, 1)]]))
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    connection: nats,
    followChild: (id, options) => followCodexChild(id, { ...options, pollMs: 20 }),
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
    transcriptSources: () => RECORDED_SOURCES,
  })
  const watched = await watchedCodex(nats)
  const follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
  const states = (): string[][] =>
    workFrames(nats, CODEX_SESSION, watched).flatMap((frame) =>
      frame.kind === "subagents" ? [subagentRows(frame.subagents)] : [],
    )
  try {
    await follower.read()
    await until("the running child", () => states().length > 0)
    expect(states()).toEqual([["notes_checker running"]])
    await appendFile(childPath(rollout.codexHome, CHILD), `${child.slice(1).join("\n")}\n`)
    await until("the child's own failure", () => states().length > 1)
    await appendFile(rollout.path, `${main.slice(10).join("\n")}\n`)
    await follower.read()
    expect(states()).toEqual([["notes_checker running"], ["notes_checker failed 01:58:17.820"]])
    expect(
      workFrames(nats, CODEX_SESSION, watched)
        .filter(({ kind }) => kind === "subagents")
        .map((frame) => frame.transcriptSources),
    ).toEqual([RECORDED_SOURCES, RECORDED_SOURCES])
  } finally {
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

test("a Codex child whose own rollout records a new turn and its clean end before the main agent records either shows running, then completed at its own end, and the main agent's later records keep that end", async () => {
  const CHILD = "01a2befc-4974-7a41-bbf3-7a2b0c74e4f5"
  const main = fixture("codex/work-0.174.0-followup.jsonl")
  const child = fixture(`codex/work-0.174.0-followup/${CHILD}.jsonl`)
  const rollout = await codexRollout(main.slice(0, 28), new Map([[CHILD, child.slice(0, 13)]]))
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    connection: nats,
    followChild: (id, options) => followCodexChild(id, { ...options, pollMs: 20 }),
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
    transcriptSources: () => RECORDED_SOURCES,
  })
  const watched = await watchedCodex(nats)
  const follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
  const states = (): string[][] =>
    workFrames(nats, CODEX_SESSION, watched).flatMap((frame) =>
      frame.kind === "subagents" ? [subagentRows(frame.subagents)] : [],
    )
  try {
    await follower.read()
    await until("the list after the first read", () => states().length > 0)
    await appendFile(childPath(rollout.codexHome, CHILD), `${child[13]}\n`)
    await until("the child's own start", () => states().length > 1)
    await appendFile(childPath(rollout.codexHome, CHILD), `${child.slice(14).join("\n")}\n`)
    await until("the child's own end", () => states().length > 2)
    await appendFile(rollout.path, `${main.slice(28).join("\n")}\n`)
    await follower.read()
    expect(states()).toEqual([
      ["notes_checker completed 23:28:54.835"],
      ["notes_checker running"],
      ["notes_checker completed 23:28:56.381"],
    ])
    expect(
      workFrames(nats, CODEX_SESSION, watched)
        .filter(({ kind }) => kind === "subagents")
        .map((frame) => frame.transcriptSources),
    ).toEqual([RECORDED_SOURCES, RECORDED_SOURCES, RECORDED_SOURCES])
  } finally {
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

function shifted(lines: readonly string[], by: number): string[] {
  return lines.map((line) => {
    const row = JSON.parse(line) as { timestamp: string; payload: Record<string, unknown> }
    row.timestamp = new Date(Date.parse(row.timestamp) + by).toISOString()
    for (const key of ["started_at_ms", "completed_at_ms"]) {
      const value = row.payload[key]
      if (typeof value === "number") row.payload[key] = value + by
    }
    return JSON.stringify(row)
  })
}

test("a Codex host that starts after a subagent's records shows it running and follows it while the Codex process that holds it runs, incomplete when that process started after the records, and takes now when the start cannot be read", async () => {
  const CHILD = "01a2bf85-075d-7660-bcd5-a256594513b5"
  const main = fixture("codex/work-0.174.0-idle-fail.jsonl")
  const child = fixture(`codex/work-0.174.0-idle-fail/${CHILD}.jsonl`)
  const before = Date.now()
  const codex = Bun.spawn(["cat"], { stdin: "pipe", stdout: "ignore" })
  try {
    const startedAt = processStartedAt(codex.pid, Date.now() + 60_000)
    expect(startedAt).toBeGreaterThanOrEqual(before - 1_500)
    expect(startedAt).toBeLessThanOrEqual(Date.now())
    const living = startedAt + 1 - Date.parse(JSON.parse(main[0] ?? "{}").timestamp)
    for (const [how, by, through, expected] of [
      ["into its second turn, Codex still running", living, 11, "notes_checker running"],
      ["in its first turn, Codex still running", living, 10, "notes_checker running"],
      ["in its first turn, Codex started after", 0, 10, "notes_checker incomplete"],
    ] as const) {
      const rollout = await codexRollout(
        shifted(main.slice(0, through), by),
        new Map([[CHILD, shifted(child.slice(0, 1), by)]]),
      )
      const opened: string[] = []
      const nats = new FakeNats()
      const stream = startCodexAgentStream({
        connection: nats,
        followChild: (id, options) => {
          opened.push(id)
          return followCodexChild(id, { ...options, pollMs: 20 })
        },
        sessionId: CODEX_SESSION,
        startedAt,
        transcriptSources: () => RECORDED_SOURCES,
      })
      const watched = await watchedCodex(nats)
      const follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
      try {
        await follower.read()
        await until(
          `the list after the first read, ${how}`,
          () => shown(workFrames(nats, CODEX_SESSION, watched)).subagents?.length,
        )
        const rows = shown(workFrames(nats, CODEX_SESSION, watched)).subagents
        expect([how, subagentRows(rows)]).toEqual([how, [expected]])
        expect([how, opened]).toEqual([how, [CHILD]])
      } finally {
        follower.stop()
        stream.stop()
        await nats.close()
      }
    }
  } finally {
    codex.kill()
    await codex.exited
  }
  expect(processStartedAt(codex.pid, BEFORE_ROWS)).toBe(BEFORE_ROWS)
})

test("a Codex host that starts after a subagent's records shows it incomplete when its own rollout gives no turn at the first read, and as that rollout says once it does", async () => {
  const CHILD = "01a2bf85-075d-7660-bcd5-a256594513b5"
  const main = fixture("codex/work-0.174.0-idle-fail.jsonl")
  const child = fixture(`codex/work-0.174.0-idle-fail/${CHILD}.jsonl`)
  const time = (line: string | undefined): number => Date.parse(JSON.parse(line ?? "{}").timestamp)
  const codexStarted = time(main[0]) - 1_000
  const before = time(main[0]) - 500
  const after = time(main.at(-1)) + 60_000
  const live = child.slice(0, 1)
  const early = shifted(live, -1_000)
  const incomplete = ["notes_checker incomplete"]
  const ownRunning = ["notes_checker running"]
  const ownFailed = ["notes_checker failed 01:58:17.820"]
  const mainFailed = ["notes_checker failed 01:58:20.424"]
  const cases: readonly {
    readonly how: string
    readonly own: readonly string[] | undefined
    readonly refused?: boolean
    readonly through?: readonly number[]
    readonly hostStarted?: number
    readonly steps?: readonly ("opens" | "main" | "turn")[]
    readonly expected: string[][]
  }[] = [
    { how: "refused", own: live, refused: true, expected: [incomplete] },
    { how: "missing", own: undefined, expected: [incomplete] },
    { how: "empty", own: [], expected: [incomplete] },
    { how: "live", own: live, expected: [ownRunning] },
    { how: "ended", own: child, expected: [ownFailed] },
    {
      how: "refused, then opens on a live subagent",
      own: live,
      refused: true,
      steps: ["opens"],
      expected: [incomplete, ownRunning],
    },
    {
      how: "refused, then opens on its end",
      own: child,
      refused: true,
      steps: ["opens"],
      expected: [incomplete, ownRunning, ownFailed],
    },
    { how: "live, only older than the main records", own: early, expected: [ownRunning] },
    {
      how: "refused, then opens on a live subagent whose records are older than the main ones",
      own: early,
      refused: true,
      steps: ["opens"],
      expected: [incomplete, ownRunning],
    },
    {
      how: "refused, launched after the host started",
      own: live,
      refused: true,
      hostStarted: before,
      expected: [ownRunning],
    },
    {
      how: "refused, with its end in the main rollout",
      own: live,
      refused: true,
      through: [main.length],
      expected: [mainFailed],
    },
    {
      how: "refused, then its end in the main rollout, then opens",
      own: live,
      refused: true,
      through: [10],
      steps: ["main", "opens"],
      expected: [incomplete, mainFailed],
    },
    {
      how: "refused, then opens, then a new main turn",
      own: live,
      refused: true,
      through: [11],
      steps: ["opens", "turn"],
      expected: [incomplete, ownRunning],
    },
  ]
  for (const { how, own, refused, through, hostStarted, steps, expected } of cases) {
    for (const lines of through ?? [10, 11]) {
      const label = `${how}, main rollout through line ${lines}`
      const rollout = await codexRollout(
        main.slice(0, lines),
        new Map(own === undefined ? [] : [[CHILD, own]]),
      )
      const ownPath = childPath(rollout.codexHome, CHILD)
      let refusing = refused === true
      let ownEvents = 0
      const realOpen = fs.open
      const opened = spyOn(fs, "open").mockImplementation(async (...args) => {
        if (refusing && args[0] === ownPath) {
          throw Object.assign(new Error("EACCES: permission denied"), { code: "EACCES" })
        }
        return realOpen(...args)
      })
      const nats = new FakeNats()
      const stream = startCodexAgentStream({
        connection: nats,
        followChild: (id, options) =>
          followCodexChild(id, {
            ...options,
            event: (event) => {
              ownEvents += 1
              options.event(event)
            },
            pollMs: 20,
          }),
        now: () => hostStarted ?? after,
        sessionId: CODEX_SESSION,
        startedAt: codexStarted,
        transcriptSources: () => RECORDED_SOURCES,
        warn: () => {},
      })
      const watched = await watchedCodex(nats)
      const follower = followRollout({ ...rollout, pollMs: 20, stream, warn: () => {} })
      const states = (): string[][] =>
        workFrames(nats, CODEX_SESSION, watched).flatMap((frame) =>
          frame.kind === "subagents" ? [subagentRows(frame.subagents)] : [],
        )
      try {
        await follower.read()
        await until(`the list after the first read, ${label}`, () => states().length > 0)
        for (const step of steps ?? []) {
          if (step === "opens") {
            refusing = false
            await until(`the subagent's own rollout, ${label}`, () => ownEvents > 0)
            continue
          }
          const more = step === "main" ? main.slice(lines) : main.slice(10, 11)
          await appendFile(rollout.path, `${more.join("\n")}\n`)
          await follower.read()
        }
        expect([label, states()]).toEqual([label, expected])
      } finally {
        opened.mockRestore()
        follower.stop()
        stream.stop()
        await nats.close()
      }
    }
  }
})

test("a watched Codex switch clears the old transcript's work before stating the next transcript", async () => {
  const first = await codexRollout(fixture("codex/work-0.174.0-collaboration.jsonl"))
  const second = await codexRollout(["{}"])
  const privateSources: TranscriptSources = { kind: "sessions", sessions: ["private-parent"] }
  const otherSources: TranscriptSources = { kind: "sessions", sessions: ["other-parent"] }
  let sources = privateSources
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    connection: nats,
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
    transcriptSources: (_session, rollout) => (rollout === first.path ? privateSources : sources),
  })
  let follower = followRollout({ ...first, pollMs: 20, stream, warn: () => {} })
  const frames = () =>
    nats.published
      .filter(({ subject }) => subject === agentStreamFramesSubject(CODEX_SESSION))
      .map(({ data }) => JSON.parse(decoder.decode(data)) as AgentStreamFrame)
  try {
    await follower.read()
    nats.emit(agentStreamControlSubject(CODEX_SESSION), JSON.stringify(watchRequest))
    await until("the old transcript's plan and subagents", () => {
      const work = shown(workFrames(nats, CODEX_SESSION))
      return (work.plan?.length ?? 0) > 0 && (work.subagents?.length ?? 0) > 0
    })
    const before = frames().length
    for (const frame of frames()) {
      if ("transcriptSources" in frame) expect(frame.transcriptSources).toEqual(privateSources)
    }
    follower.stop()
    sources = otherSources
    follower = followRollout({ ...second, pollMs: 20, stream, warn: () => {} })
    await follower.read()
    nats.emit(
      agentStreamControlSubject(CODEX_SESSION),
      JSON.stringify(replayRequest),
      "_INBOX.switched",
    )
    await until("the new transcript's replay", () => nats.repliesOn("_INBOX.switched")[0])
    const switched = frames().slice(before)
    const stateAt = switched.findIndex(
      (frame) =>
        "transcriptSources" in frame && Bun.deepEquals(frame.transcriptSources, otherSources),
    )
    expect(stateAt).toBeGreaterThanOrEqual(0)
    for (const frame of switched) {
      if (frame.kind === "plan") expect(frame.entries).toEqual([])
      if (frame.kind === "subagents") expect(frame.subagents).toEqual([])
    }
    expect(shown(switched.slice(0, stateAt).filter(isWork))).toEqual({ plan: [], subagents: [] })
    for (const frame of switched.slice(stateAt)) {
      if ("transcriptSources" in frame) expect(frame.transcriptSources).toEqual(otherSources)
    }
  } finally {
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

test.each(["completed", "held"] as const)(
  "a fixed-route Claude switch clears a %s old transcript's work before the new sources",
  async (readState) => {
    const configDir = await claudeConfig(claudeRows())
    const project = join(configDir, "projects", "-workspace")
    const firstPath = join(project, `${SESSION}.jsonl`)
    const secondPath = join(project, `${CLEARED}.jsonl`)
    await writeFile(secondPath, "")
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const closed = Promise.withResolvers<void>()
    const firstDiscovered = Promise.withResolvers<string>()
    const secondDiscovered = Promise.withResolvers<string>()
    if (readState === "held") {
      const padding = JSON.stringify({
        pad: "x".repeat(4_000),
        sessionId: SESSION,
        type: "progress",
      })
      await appendFile(firstPath, `${Array(600).fill(padding).join("\n")}\n`)
    }
    const realOpen = fs.open
    const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
      const file = await realOpen(...args)
      if (readState !== "held" || args[0] !== firstPath || args[1] !== "r") return file
      const read = file.read.bind(file)
      const close = file.close.bind(file)
      let reads = 0
      file.read = (async (...readArgs: unknown[]) => {
        if (++reads === 2) {
          entered.resolve()
          await release.promise
        }
        return Reflect.apply(read, file, readArgs)
      }) as typeof file.read
      file.close = async () => {
        await close()
        closed.resolve()
      }
      return file
    })
    const privateSources: TranscriptSources = { kind: "sessions", sessions: ["private-parent"] }
    const otherSources: TranscriptSources = { kind: "sessions", sessions: ["other-parent"] }
    let current = SESSION
    const route = "fixed-work-route"
    const live = running(undefined, route, {
      followsSessionId: false,
      now: () => BEFORE_ROWS,
      transcript: {
        configDir,
        discover: (_config, runtime) =>
          runtime === SESSION ? firstDiscovered.promise : secondDiscovered.promise,
        sessionId: SESSION,
      },
      transcriptSources: (_session, runtime) =>
        (runtime ?? current) === SESSION ? privateSources : otherSources,
    })
    try {
      await live.control(route, watchRequest)
      firstDiscovered.resolve(firstPath)
      if (readState === "held") {
        await settled("the old follower's second read with its work held", entered.promise)
        expect(shown(workFrames(live.nats, route))).toEqual({ plan: [], subagents: [] })
      } else {
        await until("the old transcript's plan and subagents", () => {
          const work = shown(workFrames(live.nats, route))
          return (work.plan?.length ?? 0) > 0 && (work.subagents?.length ?? 0) > 0
        })
      }
      const before = live.frames(route).length
      for (const frame of live.frames(route)) {
        if ("transcriptSources" in frame) expect(frame.transcriptSources).toEqual(privateSources)
      }
      current = CLEARED
      live.mod.moveSession(CLEARED)
      await live.control(route, replayRequest, "_INBOX.next-work")
      await until("the new transcript's replay", () => live.answered("_INBOX.next-work"))
      const switched = live.frames(route).slice(before)
      const stateAt = switched.findIndex(
        (frame) =>
          "transcriptSources" in frame && Bun.deepEquals(frame.transcriptSources, otherSources),
      )
      expect(stateAt).toBeGreaterThanOrEqual(0)
      for (const frame of switched) {
        if (frame.kind === "plan") expect(frame.entries).toEqual([])
        if (frame.kind === "subagents") expect(frame.subagents).toEqual([])
      }
      if (readState === "completed") {
        expect(shown(switched.slice(0, stateAt).filter(isWork))).toEqual({
          plan: [],
          subagents: [],
        })
      }
      for (const frame of switched.slice(stateAt)) {
        if ("transcriptSources" in frame) expect(frame.transcriptSources).toEqual(otherSources)
      }
      if (readState === "held") {
        const atRelease = live.nats.published.length
        release.resolve()
        await settled("the old follower to finish and close after the switch", closed.promise)
        expect(live.nats.published).toHaveLength(atRelease)
      }
      secondDiscovered.resolve(secondPath)
    } finally {
      release.resolve()
      firstDiscovered.resolve(firstPath)
      secondDiscovered.resolve(secondPath)
      opens.mockRestore()
      live.runner.stop()
      live.mod.close()
    }
  },
)

test("a Codex event whose observer switched rollouts cannot add the old plan to the new transcript", async () => {
  const first = await codexRollout(
    fixture("codex/work-0.174.0-collaboration.jsonl").filter((line) => {
      const row = JSON.parse(line)
      return row.type === "response_item" && row.payload?.name === "update_plan"
    }),
  )
  const second = await codexRollout(["{}"])
  const nats = new FakeNats()
  let sources: TranscriptSources = { kind: "sessions", sessions: ["private-parent"] }
  const stream = startCodexAgentStream({
    connection: nats,
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
    transcriptSources: () => sources,
  })
  const watched = await watchedCodex(nats)
  let next: TranscriptFollower | undefined
  let switchedAt = -1
  const follower: TranscriptFollower = followRollout({
    ...first,
    onEvent: (event) => {
      if (event.kind !== "tool-call" || event.name !== "update_plan" || next !== undefined) return
      follower.stop()
      sources = { kind: "sessions", sessions: ["other-parent"] }
      switchedAt = nats.published.length - 1
      next = followRollout({ ...second, pollMs: 20, stream, warn: () => {} })
    },
    pollMs: 20,
    stream,
    warn: () => {},
  })
  try {
    await until("the observer to attach another rollout", () => next !== undefined)
    await follower.read()
    await next?.read()
    expect(switchedAt).toBeGreaterThanOrEqual(watched)
    for (const frame of workFrames(nats, CODEX_SESSION, switchedAt)) {
      if (frame.kind === "plan") expect(frame.entries).toEqual([])
      if (frame.kind === "subagents") expect(frame.subagents).toEqual([])
    }
    nats.emit(
      agentStreamControlSubject(CODEX_SESSION),
      JSON.stringify(replayRequest),
      "_INBOX.after-observer-switch",
    )
    await until(
      "the new rollout's lists after replay",
      () => nats.repliesOn("_INBOX.after-observer-switch")[0],
    )
    expect(shown(workAfterReply(nats, CODEX_SESSION, "_INBOX.after-observer-switch"))).toEqual({
      plan: [],
      subagents: [],
    })
  } finally {
    next?.stop()
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

test("a Codex attach during an old held read clears published work and ignores the old completion", async () => {
  const first = await codexRollout(fixture("codex/work-0.174.0-collaboration.jsonl"))
  const second = await codexRollout(fixture("codex/work-0.174.0-collaboration.jsonl"))
  const third = await codexRollout(["{}"])
  const privateSources: TranscriptSources = { kind: "sessions", sessions: ["private-parent"] }
  const otherSources: TranscriptSources = { kind: "sessions", sessions: ["other-parent"] }
  let sources = privateSources
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    connection: nats,
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
    transcriptSources: () => sources,
  })
  let follower = followRollout({ ...first, pollMs: 20, stream, warn: () => {} })
  const entered = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const closed = Promise.withResolvers<void>()
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const file = await realOpen(...args)
    if (args[0] !== second.path || args[1] !== "r") return file
    const read = file.read.bind(file)
    const close = file.close.bind(file)
    file.read = (async (...readArgs: unknown[]) => {
      entered.resolve()
      await release.promise
      return Reflect.apply(read, file, readArgs)
    }) as typeof file.read
    file.close = async () => {
      await close()
      closed.resolve()
    }
    return file
  })
  try {
    await follower.read()
    nats.emit(agentStreamControlSubject(CODEX_SESSION), JSON.stringify(watchRequest))
    await until(
      "the first rollout's nonempty plan",
      () => (shown(workFrames(nats, CODEX_SESSION)).plan?.length ?? 0) > 0,
    )
    follower.stop()
    follower = followRollout({ ...second, pollMs: 20, stream, warn: () => {} })
    await settled("the second rollout's first read to be held", entered.promise)
    stream.event({
      arguments: '{"plan":[{"step":"Private held work","status":"pending"}]}',
      at: BEFORE_ROWS,
      callId: "held-plan",
      id: "held-plan",
      kind: "tool-call",
      name: "update_plan",
    })
    follower.stop()
    const switched = nats.published.length - 1
    sources = otherSources
    follower = followRollout({ ...third, pollMs: 20, stream, warn: () => {} })
    await follower.read()
    nats.emit(
      agentStreamControlSubject(CODEX_SESSION),
      JSON.stringify(replayRequest),
      "_INBOX.held-switch",
    )
    await until(
      "the new rollout's work after the held attach",
      () => nats.repliesOn("_INBOX.held-switch")[0],
    )
    for (const frame of workFrames(nats, CODEX_SESSION, switched)) {
      if (frame.kind === "plan") expect(frame.entries).toEqual([])
      if (frame.kind === "subagents") expect(frame.subagents).toEqual([])
    }
    const beforeRelease = nats.published.length
    release.resolve()
    await settled("the old held rollout to finish and close", closed.promise)
    expect(nats.published).toHaveLength(beforeRelease)
  } finally {
    release.resolve()
    opens.mockRestore()
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

test("a late first read of an earlier Codex rollout does not send the next rollout's lists before its listed children's first reads", async () => {
  const CHILD = "01a2befc-4974-7a41-bbf3-7a2b0c74e4f5"
  const main = fixture("codex/work-0.174.0-followup.jsonl")
  const first = await codexRollout(fixture("codex/work-0.174.0-collaboration.jsonl"))
  const second = await codexRollout(main.slice(0, 28), new Map([[CHILD, []]]))
  const gates = new Map([
    [first.path, Promise.withResolvers<void>()],
    [second.path, Promise.withResolvers<void>()],
  ])
  const firstClosed = Promise.withResolvers<void>()
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const file = await realOpen(...args)
    const gate = typeof args[0] === "string" ? gates.get(args[0]) : undefined
    if (gate === undefined || args[1] !== "r") return file
    const read = file.read.bind(file)
    const close = file.close.bind(file)
    file.read = (async (...readArgs: unknown[]) => {
      await gate.promise
      return Reflect.apply(read, file, readArgs)
    }) as typeof file.read
    file.close = async () => {
      await close()
      if (args[0] === first.path) firstClosed.resolve()
    }
    return file
  })
  const childReads: (() => void)[] = []
  const nats = new FakeNats()
  const stream = startCodexAgentStream({
    connection: nats,
    followChild: (_id, options) => {
      const release = options.hold()
      childReads.push(release)
      return { stop: release }
    },
    now: () => BEFORE_ROWS,
    sessionId: CODEX_SESSION,
    transcriptSources: () => RECORDED_SOURCES,
  })
  const watched = await watchedCodex(nats)
  const rows = (): string[] =>
    subagentRows(shown(workFrames(nats, CODEX_SESSION, watched)).subagents)
  let follower = followRollout({ ...first, pollMs: 20, stream, warn: () => {} })
  try {
    follower.stop()
    follower = followRollout({ ...second, pollMs: 20, stream, warn: () => {} })
    gates.get(first.path)?.resolve()
    await settled("the earlier rollout's late first read", firstClosed.promise)
    gates.get(second.path)?.resolve()
    await follower.read()
    expect([childReads.length, rows()]).toEqual([1, []])
    for (const release of childReads) release()
    expect(rows()).toEqual(["notes_checker completed 23:28:54.835"])
  } finally {
    for (const gate of gates.values()) gate.resolve()
    opens.mockRestore()
    follower.stop()
    stream.stop()
    await nats.close()
  }
})

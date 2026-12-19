import { beforeAll, describe, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { open, readFile, rename, stat, truncate, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { followRollout } from "../src/codex/codex-history"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  inboxContext,
  putInbox,
  recordQueued,
  takeInbox,
} from "../src/codex/codex-inbox"
import type { TranscriptFollower } from "../src/codex/codex-transcript"
import { historyRequest, replayRequest, settle, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"

// "Load earlier turns" for a Codex session: the host follows a rollout of every kind of the
// committed fixture, then more rows than a replay holds, and a viewer that opens after them asks
// for the older rows through the control subject, page by page, as the Agents page does.

const SESSION = "codex-history"
const MOVED = "codex-history-moved"
const UNRECORDED_SENDER = "sender not recorded: a realtime delegation or an app-server input"
/** The hosts' clock: a viewer's watch never runs out within a test. */
const NOW = 1_794_614_360_000
const FIXTURES = join(import.meta.dir, "fixtures", "codex")
const kinds = readFileSync(join(FIXTURES, "rollout-kinds.jsonl"), "utf8").trimEnd().split("\n")

/** When the rows after the committed rollout start: after its last line. */
const AFTER_KINDS = Date.parse("2026-11-13T23:59:30.000Z")

/** An assistant reply, `name`, the `index`th dated line after the committed rollout. Its words
 *  hold characters of two and three bytes, so a line's place in bytes is not its place in
 *  characters. */
function reply(name: string, index: number): string {
  return JSON.stringify({
    timestamp: new Date(AFTER_KINDS + index).toISOString(),
    type: "response_item",
    payload: {
      type: "message",
      role: "assistant",
      id: name,
      content: [{ type: "output_text", text: `Reply ${name}: déjà vu — 返信.` }],
    },
  })
}

/** Characters in another agent's long message: an event's words have no part cap of their own,
 *  so two such rows fit in a replay's byte budget and a third does not. */
const LARGE_CHARS = 190_000
const LARGE = ["large-1", "large-2", "large-3"] as const

/** Another agent's long message, `name`, the `index`th dated line after the committed rollout. */
function large(name: string, index: number): string {
  return JSON.stringify({
    timestamp: new Date(AFTER_KINDS + index).toISOString(),
    type: "inter_agent_communication",
    payload: { id: name, author: "peer", content: `${name} `.padEnd(LARGE_CHARS, "w") },
  })
}

/** A compaction an older Codex wrote with no timestamp, no ordinal and no id of its own: its row
 *  takes its identity from its words and its place from the row before it, in every process. */
const UNDATED = JSON.stringify({
  type: "compacted",
  payload: { message: "An undated compaction." },
})

/** `count` replies after the committed rollout, from its `from`th dated line. */
function padding(count: number, from = 0): string[] {
  return Array.from({ length: count }, (_, index) => reply(`padding-${index}`, from + index))
}

function rollout(lines: readonly string[]): string {
  return `${lines.join("\n")}\n`
}

const HOOK_ITEMS: readonly CodexInboxItem[] = [
  {
    content:
      "Mid-turn Dispatch words\nA person wrote to you from Dispatch (message quoted):\nNot an item boundary\nenvoy: is a word here\n\nThe sentence envoy: is not a card.",
    dispatchMessageId: "dispatch-hook",
  },
  {
    content:
      "envoy:\n  from: dispatch\n  dispatch:\n    type: issue.updated\n    payload:\n      issue_key: EXAMPLE-1\n      body: Mid-turn card about /work/new-project",
    eventId: "event-hook-card",
  },
]
const IDLE_ENVOY =
  "envoy:\n  from: peer-session\n  message: Idle Envoy words\n  note: sender note\n  body_note: body note"
const IDLE_DISPATCH = "Idle Dispatch words"

/** Keeps in the inbox `directory` what the plugin keeps when it delivers the committed rollout's
 *  messages, as codex-conversation-kinds.test.ts does: the hook context of `inbox-wrapper`, and
 *  the two lines it queued while the session was idle, under the client ids those lines carry. */
async function keepDeliveries(directory: string): Promise<void> {
  for (const item of HOOK_ITEMS) await putInbox(directory, item)
  const context = inboxContext((await takeInbox(directory, "hook")).map(({ item }) => item))
  if (!kinds.some((line) => JSON.parse(line).payload.content?.[0]?.text === context)) {
    throw new Error("the hook context is not the committed rollout's")
  }
  recordQueued(directory, "01a1d759-e820-7d5e-9a41-6c0e3b2f8a17", IDLE_ENVOY, {
    content: IDLE_ENVOY,
    eventId: "event-idle",
  })
  recordQueued(directory, "01a1d759-f248-7b21-8c3d-4e5f60718293", IDLE_DISPATCH, {
    content: IDLE_DISPATCH,
    dispatchMessageId: "dispatch-idle",
    eventId: "event-send",
  })
}

type RowFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>

function rows(frames: readonly AgentStreamFrame[]): RowFrame[] {
  return frames.filter(
    (frame): frame is RowFrame => frame.kind === "message" || frame.kind === "tool-result",
  )
}

/** The row a frame shows, as the page keys it. */
function keyOf(frame: RowFrame): string {
  return frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`
}

/** What a frame shows of its row: everything but the frame's own number on the wire. */
function shown(frame: RowFrame): unknown {
  return frame.kind === "message" ? frame.message : frame.result
}

/** `value` with each cursor a host minted for a picture's bytes as one word: each host signs its
 *  cursors with a key of its own. */
function minted(value: unknown): unknown {
  return JSON.parse(
    JSON.stringify(value, (key, field) =>
      key === "cursor" && typeof field === "string" ? "minted" : field,
    ),
  )
}

/** What the last frame of each row shows, by the row, in the order the rows were first shown. */
function shownByKey(frames: readonly AgentStreamFrame[]): Map<string, unknown> {
  return new Map(rows(frames).map((frame): [string, unknown] => [keyOf(frame), shown(frame)]))
}

/** The rows of `pages`, the first page newest, oldest first. */
function older(pages: readonly AgentStreamHistoryPage[]): RowFrame[] {
  return pages.toReversed().flatMap((page) => rows(page.frames))
}

function heading(frame: RowFrame | undefined): unknown {
  return frame?.kind === "message" ? frame.message.parts[0] : undefined
}

function jsonBytes(value: unknown): number {
  return new TextEncoder().encode(JSON.stringify(value)).length
}

/** A page count no rollout here reaches: past it a cursor repeats. */
const MAX_PAGES = 10

/** A Codex host's live view on a fake NATS connection, which follows a rollout as the server does
 *  (`followRollout`) and answers its control subject; its process began to follow the session at
 *  `now`, and the Codex process it serves started at `codexStarted`, where that is given. */
function viewer(now = NOW, codexStarted?: number) {
  const nats = new FakeNats()
  const warnings: string[] = []
  const warn = (text: string): void => {
    warnings.push(text)
  }
  const stream = startCodexAgentStream({
    connection: nats,
    now: () => now,
    sessionId: SESSION,
    warn,
    ...(codexStarted === undefined ? {} : { codexStarted }),
  })
  let follower: TranscriptFollower | undefined
  let asked = 0
  const frames = (session = SESSION): AgentStreamFrame[] =>
    nats.published
      .filter((entry) => entry.subject === agentStreamFramesSubject(session))
      .map((entry) => JSON.parse(new TextDecoder().decode(entry.data)))
  const send = (body: object, reply: string, session = SESSION): void =>
    nats.emit(agentStreamControlSubject(session), JSON.stringify(body), reply)
  const ask = async <T>(body: object, session = SESSION): Promise<T> => {
    asked += 1
    const reply = `_INBOX.${asked}`
    send(body, reply, session)
    return JSON.parse(await until(`the answer on ${reply}`, () => nats.repliesOn(reply)[0]))
  }
  return {
    nats,
    stream,
    warnings,
    frames,
    send,
    ask,
    /** Follows the rollout at `path` of the session `sessionId`, whose inbox is under the plugin
     *  state directory `stateDirectory`, from its first line, after the one it followed, as the
     *  server does at a `/new`, and waits until it has read all of it. */
    async follow(path: string, stateDirectory: string, sessionId = SESSION): Promise<void> {
      follower?.stop()
      const following = followRollout({
        path,
        pollMs: 20,
        sessionId,
        stateDirectory,
        stream,
        warn,
      })
      follower = following
      await following.read()
    },
    async watch(session = SESSION): Promise<void> {
      nats.emit(agentStreamControlSubject(session), JSON.stringify(watchRequest))
      await until(`a viewer watches ${session}`, () =>
        frames(session).some((frame) => frame.kind === "settings"),
      )
    },
    /** Each page of older rows from the cursor `before` on, until a page names no cursor. */
    async pages(
      before: string | null | undefined,
      session = SESSION,
    ): Promise<AgentStreamHistoryPage[]> {
      const read: AgentStreamHistoryPage[] = []
      for (let cursor = before; typeof cursor === "string"; ) {
        if (read.length === MAX_PAGES) throw new Error(`more than ${MAX_PAGES} pages`)
        const page = await ask<AgentStreamHistoryPage>(historyRequest(cursor), session)
        read.push(page)
        cursor = page.earlier
      }
      return read
    },
    async stop(): Promise<void> {
      follower?.stop()
      stream.stop()
      await nats.close()
    },
  }
}

const directories = temporaryDirectories("codex-history-")

describe("a Codex rollout whose older rows are past the replay", () => {
  const directory = temporaryDirectory("codex-history-long")
  /** The committed rollout, a row with no date or number, three rows too long to share one page,
   *  then more replies than a replay holds. */
  const lines = [
    ...kinds,
    UNDATED,
    ...LARGE.map((name, index) => large(name, index)),
    ...padding(450, LARGE.length),
  ]
  /** What the live view showed of each row while a viewer watched from the rollout's start. */
  let live: Map<string, unknown>
  let replay: AgentStreamReplay
  let pages: AgentStreamHistoryPage[]
  let restartedReplay: AgentStreamReplay
  let restartedPages: AgentStreamHistoryPage[]
  let oldCursorAnswers: string[]
  let warnings: string[]

  beforeAll(async () => {
    const path = join(directory, "rollout.jsonl")
    const inbox = codexInboxDirectory(directory, SESSION)
    await writeFile(path, rollout(lines))
    await keepDeliveries(inbox)
    const watching = viewer()
    try {
      await watching.watch()
      await watching.follow(path, directory)
      live = shownByKey(watching.frames())
      replay = await watching.ask<AgentStreamReplay>(replayRequest)
      pages = await watching.pages(replay.earlier)
      warnings = [...watching.warnings]
    } finally {
      await watching.stop()
    }
    // A host started again reads the same rollout and the same inbox, and a viewer opens after.
    const restarted = viewer()
    try {
      await restarted.follow(path, directory)
      await restarted.watch()
      restartedReplay = await restarted.ask<AgentStreamReplay>(replayRequest)
      // The cursor the host before signed: its refusal settles within microtasks, long before
      // the next page, which reads the rollout.
      restarted.send(historyRequest(replay.earlier ?? ""), "_INBOX.old-cursor")
      restartedPages = await restarted.pages(restartedReplay.earlier)
      await settle()
      oldCursorAnswers = restarted.nats.repliesOn("_INBOX.old-cursor")
      warnings.push(...restarted.warnings)
    } finally {
      await restarted.stop()
    }
  })

  test("keeps every older row out of the replay and names a cursor for them", () => {
    const replayed = rows(replay.frames)
    expect(replayed).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
    expect(replayed.filter((frame) => !keyOf(frame).startsWith("padding-"))).toEqual([])
    expect([...live.keys()].length).toBeGreaterThan(AGENT_STREAM_LIMITS.historyMessages)
    if (typeof replay.earlier !== "string") throw new Error("the replay named no cursor")
    expect(Buffer.byteLength(replay.earlier)).toBeLessThanOrEqual(AGENT_STREAM_HISTORY_CURSOR_BYTES)
  })

  test("pages every older row once, in rollout order, each as the live view drew it", () => {
    const all = [...older(pages), ...rows(replay.frames)]
    expect(all.map(keyOf)).toEqual([...live.keys()])
    expect(all.map(shown)).toEqual([...live.values()])
    expect(warnings).toEqual([])
  })

  test("brings each kind of the committed rollout only in a page", () => {
    const paged = new Set(older(pages).map(keyOf))
    const committed = [...live.keys()].filter(
      (key) => !key.startsWith("padding-") && !key.startsWith("e:large-"),
    )
    expect(committed.filter((key) => !paged.has(key))).toEqual([])
    for (const key of [
      // Bundled context, each item its own row.
      "e:msg_01a1d759-e45d-7e00-b915-a27f84684ee4:0",
      "e:user-bundle:1",
      // What the hook and `codex queue` delivered, named from the session's inbox.
      "inbox-wrapper:0",
      "e:inbox-wrapper:1",
      "idle-dispatch",
      "e:idle-envoy",
      // A tool call and its result, and a code-mode script's nested call and its result.
      "fc_20",
      "t:call_20",
      "exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034",
      "t:exec-9cb3bd19-bdef-4ff5-b0f0-8eb123bf1034",
      // The thread goal's objective, an output Codex writes with no call.
      "e:fco_01a28853-b463-7010-8651-6be8fe1bbeea",
      // Codex's notes for a local file, held until the UserMessage that tells them apart.
      "e:local-image-unread-input:1",
      "e:local-audio-format-input:1",
      // A whole delegation-shaped message with no client id has no recorded sender.
      "e:realtime-delegation",
    ]) {
      expect(paged.has(key)).toBe(true)
    }
  })

  test("cuts a page at its byte budget and goes on from the row it stopped at", () => {
    expect(pages.map((page) => typeof page.earlier)).toEqual(["string", "string", "undefined"])
    for (const page of pages) {
      expect(rows(page.frames).length).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyMessages)
      expect(jsonBytes(page.frames)).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyBytes)
      expect(Buffer.byteLength(page.earlier ?? "")).toBeLessThanOrEqual(
        AGENT_STREAM_HISTORY_CURSOR_BYTES,
      )
    }
    const [newest, cut, oldest] = pages.map((page) => rows(page.frames).map(keyOf))
    expect(newest).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
    expect(cut?.slice(0, 2)).toEqual(["e:large-2", "e:large-3"])
    expect(cut).not.toContain("e:large-1")
    expect(oldest?.at(-1)).toBe("e:large-1")
  })

  test("a restarted host reads the same rollout into the same replay and pages, and refuses the cursor of the host before it", () => {
    expect(minted(rows(restartedReplay.frames).map(shown))).toEqual(
      minted(rows(replay.frames).map(shown)),
    )
    expect(minted(restartedPages.map((page) => rows(page.frames).map(shown)))).toEqual(
      minted(pages.map((page) => rows(page.frames).map(shown))),
    )
    expect(oldCursorAnswers).toEqual([])
  })

  test("keeps each delivered row's sender and Dispatch message on its page, after a restart too", () => {
    for (const read of [pages, restartedPages]) {
      const paged = new Map(older(read).map((frame): [string, RowFrame] => [keyOf(frame), frame]))
      expect(paged.get("idle-dispatch")).toMatchObject({
        message: { dispatchMessageId: "dispatch-idle", role: "user" },
      })
      expect(paged.get("inbox-wrapper:0")).toMatchObject({
        message: { dispatchMessageId: "dispatch-hook", role: "user" },
      })
      for (const [key, origin] of [
        ["e:idle-envoy", "Envoy message from peer-session"],
        ["e:inbox-wrapper:1", "Envoy message from dispatch"],
        ["e:realtime-delegation", UNRECORDED_SENDER],
      ] as const) {
        expect(heading(paged.get(key))).toEqual({
          text: `${origin}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
          type: "text",
        })
      }
    }
  })
})

test("brings in one page the rows a replay's byte budget leaves out, from the rows its ring holds", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const inbox = codexInboxDirectory(directory, SESSION)
  await writeFile(path, rollout([...kinds, ...LARGE.map((name, index) => large(name, index))]))
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const live = shownByKey(host.frames())
    expect(live.size).toBeLessThan(AGENT_STREAM_LIMITS.historyMessages)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    expect(rows(replay.frames).map(keyOf)).toEqual(["e:large-2", "e:large-3"])
    const pages = await host.pages(replay.earlier)
    expect(pages).toHaveLength(1)
    const all = [...older(pages), ...rows(replay.frames)]
    expect(all.map(keyOf)).toEqual([...live.keys()])
    expect(all.map(shown)).toEqual([...live.values()])
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

/** A recorded Codex 0.171.0 terminal session whose turn starts a task with `create_thread`, and
 *  that task's own rollout, whose one command is `wc -l < notes.txt` (`TASK_COMMAND`). */
const TASK_SESSION = readFileSync(join(FIXTURES, "rollout-0.171.0-tasks.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const TASK_ROLLOUT = readFileSync(join(FIXTURES, "rollout-0.171.0-tasks-child.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const TASK_THREAD = "01a28a83-b04b-7210-9c04-b4432377099b"
const TASK_COMMAND = "call_DVvzE6m1YqnS7V6FYHkVhghW"

/** The output Codex gives `exec_command` while its process runs on: its header, with the
 *  process's session id above `Output:` (core/src/tools/context.rs:555-577 at rust-v0.171.0). */
const RUNNING_OUTPUT =
  "Chunk ID: 7c1e2a\nWall time: 10.0012 seconds\nProcess running with session ID 7\nOriginal token count: 4\nOutput:\nrunning 12 tests\n"

/** The session's own `exec_command` `make test`, whose output says its process runs on, and
 *  whose record has not come. */
const YIELDED = [
  {
    timestamp: "2026-12-18T18:56:57.000Z",
    type: "response_item",
    payload: {
      arguments: JSON.stringify({ cmd: "make test" }),
      call_id: "call_yielded",
      id: "fc_yielded",
      name: "exec_command",
      type: "function_call",
    },
  },
  {
    timestamp: "2026-12-18T18:57:07.000Z",
    type: "response_item",
    payload: {
      call_id: "call_yielded",
      id: "fco_yielded",
      output: RUNNING_OUTPUT,
      type: "function_call_output",
    },
  },
].map((line) => JSON.stringify(line))

// A command whose output says its process runs on is work of its call that its record ends
// (`CodexSubagents.command`), and every place that draws it reads that work: one this process
// follows runs, and one an earlier process ran, whose record never came, ended with that process.
const yieldedCommands = [
  ["while its process runs", NOW, "in_progress"],
  ["where an earlier process ran it", 1_800_000_000_000, "incomplete"],
] as const
test.each(yieldedCommands)(
  "reads a command whose output says its process runs on alike in the session's rows, on a page of earlier turns, and in a task's rows and card, %s",
  async (_label, now, status) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    await writeFile(
      path,
      rollout([
        ...TASK_SESSION.slice(0, 5),
        ...YIELDED,
        ...padding(AGENT_STREAM_LIMITS.historyMessages + 1),
      ]),
    )
    const output = JSON.parse(TASK_ROLLOUT[5] ?? "{}")
    await writeFile(
      join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
      rollout([
        ...TASK_ROLLOUT.slice(0, 4),
        JSON.stringify({ ...output, payload: { ...output.payload, output: RUNNING_OUTPUT } }),
      ]),
    )
    const host = viewer(now)
    try {
      await host.watch()
      await host.follow(path, directory)
      const card = await until("the task's command on its card", () => {
        const listed = host.frames().findLast((frame) => frame.kind === "subagents")
        const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
        return task?.recentCalls === undefined ? undefined : task
      })
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      expect(rows(replay.frames).map(keyOf)).not.toContain("t:call_yielded")
      const paged = older(await host.pages(replay.earlier))
      const taskPage = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
      const statusOf = (frames: readonly RowFrame[], call: string) => {
        const result = frames.findLast(
          (frame) => frame.kind === "tool-result" && frame.result.toolCallId === call,
        )
        return result?.kind === "tool-result" ? result.result.status : undefined
      }
      expect({
        card: card.recentCalls?.find((call) => call.toolName === "exec_command")?.status,
        page: statusOf(paged, "call_yielded"),
        rows: statusOf(rows(host.frames()), "call_yielded"),
        taskRows: statusOf(rows(taskPage.frames), TASK_COMMAND),
      }).toEqual({ card: status, page: status, rows: status, taskRows: status })
    } finally {
      await host.stop()
    }
  },
)

/** The part of the call `callId` in the last frame of `frames` that holds it. */
function callPartIn(frames: readonly RowFrame[], callId: string) {
  for (const frame of frames.toReversed()) {
    if (frame.kind !== "message") continue
    const part = frame.message.parts.find(
      (each) => each.type === "tool-call" && each.toolCallId === callId,
    )
    if (part?.type === "tool-call") return part
  }
  return undefined
}

/** The status the part of the call `callId` goes out with in the last frame of `frames` that
 *  holds it. */
function callStatusIn(frames: readonly RowFrame[], callId: string): string | undefined {
  return callPartIn(frames, callId)?.status
}

/** A line of the session's rollout of the type `type`, dated `seconds` past 23:59 of the committed
 *  rollout's day, before the rows after it start (`AFTER_KINDS`). */
function turnLine(seconds: number, type: string, payload: object): string {
  return JSON.stringify({
    timestamp: new Date(AFTER_KINDS - 30_000 + seconds * 1_000).toISOString(),
    type,
    payload,
  })
}

/** A turn whose `exec_command` `sleep 600` has no output, and that Codex ended with its record of
 *  the turn's abort where `aborted`. */
function unansweredTurn(aborted: boolean): string[] {
  return [
    turnLine(26, "event_msg", { type: "task_started", turn_id: "turn-cut" }),
    turnLine(27, "response_item", {
      arguments: JSON.stringify({ cmd: "sleep 600" }),
      call_id: "call_unanswered",
      id: "fc_unanswered",
      name: "exec_command",
      type: "function_call",
    }),
    ...(aborted
      ? [
          turnLine(28, "event_msg", {
            reason: "interrupted",
            turn_id: "turn-cut",
            type: "turn_aborted",
          }),
        ]
      : []),
  ]
}

/** When the Codex process of a host taken up after the turns of these rollouts started, and when
 *  the host itself began to follow the session. */
const RESUMED_CODEX = 1_800_000_000_000
const RESUMED_HOST = RESUMED_CODEX + 1_000

// A call with no result ends `incomplete` at the turn boundary its owner recorded: the rollout's
// record of the turn's end, or the end of the earlier Codex process that wrote the turn and no
// end of it. A page past the ring reads it so, as the session's rows do.
const unansweredForms = [
  ["after its turn's end record", true, NOW, undefined],
  ["after the earlier process that wrote its turn ended", false, RESUMED_HOST, RESUMED_CODEX],
] as const
test.each(unansweredForms)(
  "reads a call left with no result as incomplete on a page of earlier turns, %s",
  async (_label, aborted, now, codexStarted) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    await writeFile(
      path,
      rollout([...unansweredTurn(aborted), ...padding(AGENT_STREAM_LIMITS.historyMessages + 1)]),
    )
    const host = viewer(now, codexStarted)
    try {
      await host.watch()
      await host.follow(path, directory)
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      expect(rows(replay.frames).map(keyOf)).not.toContain("fc_unanswered")
      const paged = older(await host.pages(replay.earlier))
      expect(callStatusIn(paged, "call_unanswered")).toBe("incomplete")
    } finally {
      await host.stop()
    }
  },
)

test("reads a call an earlier process left with no result as incomplete on the session's rows once its rollout is read", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(unansweredTurn(false)))
  const host = viewer(RESUMED_HOST, RESUMED_CODEX)
  try {
    await host.watch()
    await host.follow(path, directory)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    expect({
      live: callStatusIn(rows(host.frames()), "call_unanswered"),
      replay: callStatusIn(rows(replay.frames), "call_unanswered"),
    }).toEqual({ live: "incomplete", replay: "incomplete" })
  } finally {
    await host.stop()
  }
})

// The earlier process is Codex's, never this plugin's: a plugin started again, or handed the
// session, while one Codex process runs a turn follows that turn, its call with no result and its
// command that runs on alike.
test("keeps a turn the Codex process began before the plugin started again running", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(
    path,
    rollout([
      turnLine(25, "session_meta", { cwd: "/work/new-project", history_mode: "paginated" }),
      ...unansweredTurn(false),
      turnLine(28, "response_item", {
        arguments: JSON.stringify({ cmd: "make test" }),
        call_id: "call_yielded",
        id: "fc_yielded",
        name: "exec_command",
        type: "function_call",
      }),
      turnLine(29, "response_item", {
        call_id: "call_yielded",
        id: "fco_yielded",
        output: RUNNING_OUTPUT,
        type: "function_call_output",
      }),
    ]),
  )
  const host = viewer(RESUMED_HOST, AFTER_KINDS - 60_000)
  try {
    await host.watch()
    await host.follow(path, directory)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const command = rows(replay.frames).findLast(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_yielded",
    )
    expect({
      call: callStatusIn(rows(replay.frames), "call_unanswered"),
      command: command?.kind === "tool-result" ? command.result.status : undefined,
    }).toEqual({ call: "in_progress", command: "in_progress" })
  } finally {
    await host.stop()
  }
})

/** The line of a task's own rollout in which its `apply_patch` call asks to add a file, which no
 *  output follows: its process ended during the call. */
const TASK_PATCH = JSON.stringify({
  timestamp: "2026-12-18T18:57:00.250Z",
  type: "response_item",
  payload: {
    call_id: "call_task_patch",
    id: "ctc_task_patch",
    input: "*** Begin Patch\n*** Add File: count.txt\n+3\n*** End Patch\n",
    name: "apply_patch",
    status: "completed",
    type: "custom_tool_call",
  },
})

/**
 * The call of the tool `toolName` on the card of the task the recorded session starts, and the
 * rows of the task's page, read by a host that began to follow the session at `now`, where the
 * task's own rollout ends with `last`, that call with no output.
 */
async function unansweredTaskCall(now: number, last: string, toolName: string) {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(TASK_SESSION.slice(0, 5)))
  await writeFile(
    join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
    rollout([...TASK_ROLLOUT.slice(0, 3), last]),
  )
  const host = viewer(now)
  try {
    await host.watch()
    await host.follow(path, directory)
    const card = await until(`the task's ${toolName} call on its card`, () => {
      const listed = host.frames().findLast((frame) => frame.kind === "subagents")
      const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
      return task?.recentCalls?.some((call) => call.toolName === toolName) === true
        ? task
        : undefined
    })
    const taskPage = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
    return {
      call: card.recentCalls?.find((call) => call.toolName === toolName),
      page: rows(taskPage.frames),
    }
  } finally {
    await host.stop()
  }
}

// A task whose process ended during its `apply_patch` has ended, so its page and its card read
// the call it left with no result `incomplete`; while that process runs, the call runs.
const patchingTasks = [
  ["while its process runs", NOW, "in_progress"],
  ["once the earlier process that ran it ended", 1_800_000_000_000, "incomplete"],
] as const
test.each(patchingTasks)(
  "reads a task's apply_patch call with no result alike on its page and its card, %s",
  async (_label, now, status) => {
    const { call, page } = await unansweredTaskCall(now, TASK_PATCH, "apply_patch")
    expect({ card: call?.status, page: callStatusIn(page, "call_task_patch") }).toEqual({
      card: status,
      page: status,
    })
  },
)

/** The line of a task's own rollout in which it starts a subagent of its own with V1's
 *  `spawn_agent`, which no output follows: its process ended during the call. */
const TASK_SPAWN = JSON.stringify({
  timestamp: "2026-12-18T18:57:00.250Z",
  type: "response_item",
  payload: {
    arguments: JSON.stringify({ message: "Count the lines of notes.txt." }),
    call_id: "call_task_spawn",
    id: "fc_task_spawn",
    name: "spawn_agent",
    namespace: "multi_agent_v1",
    type: "function_call",
  },
})

// A subagent call whose turn ended with no result started no task its records name, so it is
// titled by its tool's name, on the task's card as on its page.
const spawningTasks = [
  ["while its process runs", NOW, "in_progress", "Count the lines of notes.txt."],
  ["once the earlier process that ran it ended", 1_800_000_000_000, "incomplete", "spawn_agent"],
] as const
test.each(spawningTasks)(
  "titles a task's own spawn_agent call with no result alike on its page and its card, %s",
  async (_label, now, status, title) => {
    const { call, page } = await unansweredTaskCall(now, TASK_SPAWN, "spawn_agent")
    const part = callPartIn(page, "call_task_spawn")
    expect({
      card: { kind: call?.kind, status: call?.status, title: call?.title ?? call?.toolName },
      page: { kind: part?.kind, status: part?.status, title: part?.title },
    }).toEqual({
      card: { kind: "subagent", status, title },
      page: { kind: "subagent", status, title },
    })
  },
)

const CHILD_THREAD = "01a28853-bd72-7e81-abef-00f93d2243c0"
/** The picture the committed rollout's `view_image` output holds, as base64. */
const PICTURE =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

test("follows the subagent's own rollout beside the session's, and answers its rows and a picture's bytes through the cursors the frames carry", async () => {
  const directory = directories()
  const path = join(
    directory,
    "rollout-2026-11-13T23-59-00-01a1d759-d095-7453-9f17-07e18e58c9be.jsonl",
  )
  const inbox = codexInboxDirectory(directory, SESSION)
  await writeFile(path, rollout(kinds))
  await writeFile(
    join(directory, `rollout-2026-11-13T23-59-22-${CHILD_THREAD}.jsonl`),
    readFileSync(join(FIXTURES, "rollout-kinds-child.jsonl")),
  )
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const subagent = await until("the subagent's own rollout read to its end", () => {
      const last = host.frames().findLast((frame) => frame.kind === "subagents")
      const entry = last?.kind === "subagents" ? last.subagents[0] : undefined
      return entry?.recentCalls?.[0]?.status === "completed" && entry.state === "completed"
        ? entry
        : undefined
    })
    expect(subagent).toMatchObject({
      id: CHILD_THREAD,
      toolCallId: "call_Fsi0vkvz0zBfMdMpaR9MIKK0",
      toolCount: 1,
    })
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(subagent.transcript ?? ""))
    expect(rows(page.frames).map(keyOf)).toEqual([
      "01a28853-bd90-7c21-b09c-099bd1cbeb9e",
      "fc_067d557cc854685d016b24f2a02fc887d1a8df3d5eb615e34d",
      "t:call_BxV0vFyWvCVfcALdOMM87UiS",
      "msg_067d557cc854685d016b24f2a16afc87d1b2daf1c98c5cbdc6",
    ])
    const result = rows(host.frames()).findLast(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_pinned_view",
    )
    const image = result?.kind === "tool-result" ? result.result.images?.[0] : undefined
    expect(image).toMatchObject({ bytes: 70, mimeType: "image/png" })
    const piece = await host.ask<AgentStreamImagePiece>(historyRequest(image?.cursor ?? ""))
    expect(piece).toEqual({
      frames: [],
      image: { data: PICTURE },
      kind: "history",
      session_id: SESSION,
      v: 1,
    })
    expect(Buffer.from(piece.image.data, "base64")).toHaveLength(70)
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

/** The committed rollout's `view_image` call, its record and its output, which holds `PICTURE`,
 *  as lines of a task's own rollout. */
const TASK_VIEW = kinds.slice(143, 146).map((raw, index) =>
  JSON.stringify({
    ...JSON.parse(raw),
    timestamp: new Date(Date.parse("2026-12-18T18:57:00.250Z") + index).toISOString(),
  }),
)

/** A watched host that follows the recorded session whose task's own rollout ends with
 *  `TASK_VIEW`, in the plugin state directory `directory`, and the picture the task's page lists. */
async function taskPicture(directory: string) {
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(TASK_SESSION.slice(0, 5)))
  await writeFile(
    join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
    rollout([...TASK_ROLLOUT.slice(0, 3), ...TASK_VIEW]),
  )
  const host = viewer()
  await host.watch()
  await host.follow(path, directory)
  const card = await until("the task's view_image call on its card", () => {
    const listed = host.frames().findLast((frame) => frame.kind === "subagents")
    const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
    return task?.recentCalls?.some((call) => call.toolName === "view_image") === true
      ? task
      : undefined
  })
  const page = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
  const result = rows(page.frames).find(
    (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_pinned_view",
  )
  return { host, image: result?.kind === "tool-result" ? result.result.images?.[0] : undefined }
}

// A task's page lists the pictures its rows hold as the session's rows do, each under a locator
// that names the task's thread, and their bytes are read again from the task's own rollout.
test("lists a picture a task's row holds on the task's page, and answers its bytes from the task's rollout", async () => {
  const { host, image } = await taskPicture(directories())
  try {
    expect(image).toMatchObject({ bytes: 70, mimeType: "image/png" })
    const piece = await host.ask<AgentStreamImagePiece>(historyRequest(image?.cursor ?? ""))
    expect(piece.image.data).toBe(PICTURE)
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

// Only a subagent the session holds names a rollout a picture is read from: once the session
// follows another rollout, the task's picture names a thread it did not start.
test("answers nothing for a picture whose locator names a thread the session does not hold", async () => {
  const directory = directories()
  const { host, image } = await taskPicture(directory)
  try {
    expect(image).toMatchObject({ bytes: 70, mimeType: "image/png" })
    const other = join(directory, "other.jsonl")
    await writeFile(other, rollout(kinds.slice(143, 146)))
    await host.follow(other, directory)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const result = rows(replay.frames).find(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_pinned_view",
    )
    const own = result?.kind === "tool-result" ? result.result.images?.[0] : undefined
    host.send(historyRequest(image?.cursor ?? ""), "_INBOX.forgotten")
    // The session's own picture is read from its rollout's file, so its answer comes after the
    // request before it, which the thread's lookup ends before any file is read.
    const piece = await host.ask<AgentStreamImagePiece>(historyRequest(own?.cursor ?? ""))
    expect(piece.image.data).toBe(PICTURE)
    expect(host.nats.repliesOn("_INBOX.forgotten")).toEqual([])
  } finally {
    await host.stop()
  }
})

// The same whole block keeps its words and place in the live view and on a page, after a host
// restart too. The first and later no-id blocks name no sender; a terminal's client id keeps the
// person's row, and queued delivery records keep the Dispatch tag or Envoy sender.
test.each([
  ["an interactive session", "cli"],
  ["a session codex exec started", "exec"],
  ["a rollout with no session_meta", undefined],
] as const)(
  "in %s, live, history and restarted history keep each delegation-shaped message's words, order and recorded sender",
  async (_label, source) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    const inbox = codexInboxDirectory(directory, SESSION)
    const block =
      " \n<realtime_delegation>\n  <input>Answer it.</input>\n  <transcript_delta>user: What changed — ✓?</transcript_delta>\n</realtime_delegation>\n "
    const queuedAt = 1_794_614_400_000
    const queueClientId = (ms: number): string => {
      const time = ms.toString(16).padStart(12, "0")
      return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
    }
    recordQueued(inbox, queueClientId(queuedAt + 40), block, {
      content: block,
      dispatchMessageId: "delegation-send",
      eventId: "event-send",
    })
    recordQueued(inbox, queueClientId(queuedAt + 1_040), block, {
      content: block,
      eventId: "event-envoy",
    })
    const line = (index: number, type: string, payload: object): string =>
      JSON.stringify({ timestamp: new Date(AFTER_KINDS - 10 + index).toISOString(), type, payload })
    const userMessage = (index: number, id: string, clientId?: string): string =>
      line(index, "event_msg", {
        type: "item_completed",
        item: {
          type: "UserMessage",
          id,
          ...(clientId === undefined ? {} : { client_id: clientId }),
          content: [{ type: "text", text: block, text_elements: [] }],
        },
      })
    await writeFile(
      path,
      rollout([
        ...(source === undefined ? [] : [line(0, "session_meta", { cwd: "/w", source })]),
        line(1, "event_msg", {
          type: "thread_settings_applied",
          thread_settings: { approval_policy: "never", cwd: "/w" },
        }),
        line(2, "event_msg", { type: "task_started", turn_id: "settings-turn" }),
        userMessage(3, "first-delegation"),
        userMessage(4, "typed", "8b73ada1-99dd-4315-9f41-a8da79cae2a5"),
        userMessage(5, "dispatch", queueClientId(queuedAt + 40)),
        userMessage(6, "envoy", queueClientId(queuedAt + 1_040)),
        userMessage(7, "later-delegation"),
        line(8, "event_msg", { type: "task_complete", turn_id: "settings-turn" }),
        // Enough newer rows that these reach a viewer only on a history page, not in its replay.
        ...padding(210),
      ]),
    )
    /** What a host draws: live, where a viewer watches from the rollout's start, and on the
     *  pages before its replay. */
    const drawn = async (watchFirst: boolean) => {
      const host = viewer()
      try {
        if (watchFirst) await host.watch()
        await host.follow(path, directory)
        if (!watchFirst) await host.watch()
        const replay = await host.ask<AgentStreamReplay>(replayRequest)
        const paged = older(await host.pages(replay.earlier))
        return {
          live: rows(host.frames()).filter((frame) => !keyOf(frame).startsWith("padding-")),
          paged,
          warnings: [...host.warnings],
        }
      } finally {
        await host.stop()
      }
    }
    const first = await drawn(true)
    // A host started again reads the same rollout and inbox, and a viewer opens after it has.
    const restarted = await drawn(false)
    const keys = ["e:first-delegation", "typed", "dispatch", "e:envoy", "e:later-delegation"]
    expect(first.live.map(keyOf)).toEqual(keys)
    const unrecordedHeading = {
      text: `${UNRECORDED_SENDER}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
      type: "text",
    }
    expect(first.live.map(shown)).toEqual([
      expect.objectContaining({
        id: "e:first-delegation",
        parts: [unrecordedHeading, { text: block, type: "text" }],
      }),
      expect.objectContaining({ id: "typed", parts: [{ text: block, type: "text" }] }),
      expect.objectContaining({
        id: "dispatch",
        dispatchMessageId: "delegation-send",
        parts: [{ text: block, type: "text" }],
      }),
      expect.objectContaining({
        id: "e:envoy",
        parts: [
          { text: `Envoy message${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
          { text: block, type: "text" },
        ],
      }),
      expect.objectContaining({
        id: "e:later-delegation",
        parts: [unrecordedHeading, { text: block, type: "text" }],
      }),
    ])
    for (const paged of [first.paged, restarted.paged]) {
      expect(paged.map(keyOf).slice(0, keys.length)).toEqual(keys)
      expect(paged.slice(0, keys.length).map(shown)).toEqual(first.live.map(shown))
    }
    expect([...first.warnings, ...restarted.warnings]).toEqual([])
  },
)

test("a moved session pages only its own rollout, and a page asked of the session before never reaches it", async () => {
  const directory = directories()
  const before = join(directory, "before.jsonl")
  const after = join(directory, "after.jsonl")
  const inbox = codexInboxDirectory(directory, SESSION)
  await writeFile(before, rollout([...kinds, ...padding(210)]))
  await writeFile(
    after,
    rollout(Array.from({ length: 205 }, (_, index) => reply(`moved-${index}`, index))),
  )
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.follow(before, directory)
    await host.watch()
    const old = await host.ask<AgentStreamReplay>(replayRequest)
    if (typeof old.earlier !== "string") throw new Error("the replay named no cursor")
    // A page of the old session asked as the session moves, which the move overtakes.
    host.send(historyRequest(old.earlier), "_INBOX.late")
    host.stream.rebind(MOVED)
    await host.follow(after, directory, MOVED)
    await host.watch(MOVED)
    const replay = await host.ask<AgentStreamReplay>(replayRequest, MOVED)
    // The old session's cursor, signed for a rollout the moved session no longer reads: its
    // refusal settles within microtasks, long before the next page, which reads the rollout.
    host.send(historyRequest(old.earlier), "_INBOX.old-cursor", MOVED)
    const pages = await host.pages(replay.earlier, MOVED)
    await settle()
    expect(host.nats.repliesOn("_INBOX.late")).toEqual([])
    expect(host.nats.repliesOn("_INBOX.old-cursor")).toEqual([])
    expect(older(pages).map(keyOf)).toEqual(["moved-0", "moved-1", "moved-2", "moved-3", "moved-4"])
    const drawn = [...older(pages), ...rows(replay.frames), ...rows(host.frames(MOVED))]
    expect(drawn.filter((frame) => !keyOf(frame).startsWith("moved-"))).toEqual([])
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

/** Changes the rollout at `path` under the live view that read it. */
const changes: readonly (readonly [string, (path: string) => Promise<void>, string])[] = [
  [
    "written over",
    async (path) => {
      // The same number of bytes, so only the words of one row the page reads change.
      const words = Buffer.from("Reply PADDING-5:")
      const at = (await readFile(path)).indexOf("Reply padding-5:")
      const file = await open(path, "r+")
      try {
        await file.write(words, 0, words.length, at)
      } finally {
        await file.close()
      }
    },
    "a line of the rollout is no longer the one the live view read",
  ],
  [
    "replaced",
    async (path) => {
      await writeFile(`${path}.next`, `${await readFile(path, "utf8")}${reply("after", 999)}\n`)
      await rename(`${path}.next`, path)
    },
    "the rollout was replaced",
  ],
  [
    "cut short",
    async (path) => truncate(path, Math.floor((await stat(path)).size / 2)),
    "the rollout was cut short",
  ],
]

test.each(changes)(
  "refuses a page of a rollout %s since the live view read it, with the reason, and draws no row from it",
  async (_label, change, reason) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    const inbox = codexInboxDirectory(directory, SESSION)
    await writeFile(path, rollout([...kinds, ...padding(210)]))
    await keepDeliveries(inbox)
    const host = viewer()
    try {
      await host.follow(path, directory)
      await host.watch()
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      if (typeof replay.earlier !== "string") throw new Error("the replay named no cursor")
      await change(path)
      host.send(historyRequest(replay.earlier), "_INBOX.changed")
      const refusal = await until("the page's refusal", () =>
        host.warnings.find((warning) => warning.includes("was refused")),
      )
      expect(refusal).toContain(reason)
      // The refusal is the page's last step that waits on anything: the answer it would have
      // sent comes within the microtasks a settle drains.
      await settle()
      expect(host.nats.repliesOn("_INBOX.changed")).toEqual([])
    } finally {
      await host.stop()
    }
  },
)

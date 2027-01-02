import { heapStats } from "bun:jsc"
import { beforeAll, describe, expect, test } from "bun:test"
import { appendFileSync, existsSync, readFileSync } from "node:fs"
import {
  appendFile,
  mkdir,
  open,
  readdir,
  readFile,
  rename,
  stat,
  truncate,
  writeFile,
} from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  capAgentStreamText,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { followRollout, stopFollowing } from "../src/codex/codex-history"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  inboxContext,
  inboxDeliveries,
  putInbox,
  recordQueued,
  takeInbox,
} from "../src/codex/codex-inbox"
import { CODEX_CALLS_KEPT } from "../src/codex/codex-tool-kinds"
import { type TranscriptFollower, transcriptReader } from "../src/codex/codex-transcript"
import { historyRequest, replayRequest, settle, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"
import { withoutToolFields } from "./codex-tool-fields"

const SESSION = "codex-history"
const MOVED = "codex-history-moved"
const UNRECORDED_SENDER = "sender not recorded: a realtime delegation or an app-server input"
const NOW = 1_794_614_360_000
const FIXTURES = join(import.meta.dir, "fixtures", "codex")
const kinds = readFileSync(join(FIXTURES, "rollout-kinds.jsonl"), "utf8").trimEnd().split("\n")

const AFTER_KINDS = Date.parse("2026-11-13T23:59:30.000Z")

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

const LARGE_CHARS = 190_000
const LARGE = ["large-1", "large-2", "large-3"] as const

function large(name: string, index: number): string {
  return JSON.stringify({
    timestamp: new Date(AFTER_KINDS + index).toISOString(),
    type: "inter_agent_communication",
    payload: { id: name, author: "peer", content: `${name} `.padEnd(LARGE_CHARS, "w") },
  })
}

const UNDATED = JSON.stringify({
  type: "compacted",
  payload: { message: "An undated compaction." },
})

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

async function keepDeliveries(directory: string): Promise<void> {
  for (const item of HOOK_ITEMS) await putInbox(directory, item)
  const context = inboxContext((await takeInbox(directory, "hook")).map(({ item }) => item))
  if (!kinds.some((line) => JSON.parse(line).payload.content?.[0]?.text === context)) {
    throw new Error("the hook context is not the committed rollout's")
  }
  recordQueued(
    directory,
    IDLE_ENVOY,
    { content: IDLE_ENVOY, eventId: "event-idle" },
    1_794_614_355_900,
  )
  recordQueued(
    directory,
    IDLE_DISPATCH,
    { content: IDLE_DISPATCH, dispatchMessageId: "dispatch-idle", eventId: "event-send" },
    1_794_614_358_500,
  )
}

type RowFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>

function rows(frames: readonly AgentStreamFrame[]): RowFrame[] {
  return frames.filter(
    (frame): frame is RowFrame => frame.kind === "message" || frame.kind === "tool-result",
  )
}

function keyOf(frame: RowFrame): string {
  return frame.kind === "message" ? frame.message.id : `t:${frame.result.toolCallId}`
}

function shown(frame: RowFrame): unknown {
  return frame.kind === "message" ? frame.message : frame.result
}

function shownByKey(frames: readonly AgentStreamFrame[]): Map<string, unknown> {
  return new Map(rows(frames).map((frame): [string, unknown] => [keyOf(frame), shown(frame)]))
}

function older(pages: readonly AgentStreamHistoryPage[]): RowFrame[] {
  return pages.toReversed().flatMap((page) => rows(page.frames))
}

function heading(frame: RowFrame | undefined): unknown {
  return frame?.kind === "message" ? frame.message.parts[0] : undefined
}

function jsonBytes(value: unknown): number {
  return new TextEncoder().encode(JSON.stringify(value)).length
}

const MAX_PAGES = 10

function viewer(startedAt?: number, now = NOW) {
  const nats = new FakeNats()
  const warnings: string[] = []
  const warn = (text: string): void => {
    warnings.push(text)
  }
  const stream = startCodexAgentStream({
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    connection: nats,
    now: () => now,
    sessionId: SESSION,
    warn,
    ...(startedAt === undefined ? {} : { startedAt }),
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
    async follow(path: string, inboxDirectory: string): Promise<void> {
      follower?.stop()
      const following = followRollout({ inboxDirectory, path, pollMs: 20, stream, warn })
      follower = following
      await following.read()
    },
    async read(): Promise<void> {
      await follower?.read()
    },
    async watch(session = SESSION): Promise<void> {
      nats.emit(agentStreamControlSubject(session), JSON.stringify(watchRequest))
      await until(`a viewer watches ${session}`, () =>
        frames(session).some((frame) => frame.kind === "settings"),
      )
    },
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
      await stopFollowing(follower, stream)
      await nats.close()
    },
  }
}

const directories = temporaryDirectories("codex-history-")

describe("a Codex rollout whose older rows are past the replay", () => {
  const directory = temporaryDirectory("codex-history-long")
  const lines = [
    ...kinds,
    UNDATED,
    ...LARGE.map((name, index) => large(name, index)),
    ...padding(450, LARGE.length),
  ]
  let live: Map<string, unknown>
  let replay: AgentStreamReplay
  let pages: AgentStreamHistoryPage[]
  let movedPages: AgentStreamHistoryPage[]
  let restartedReplay: AgentStreamReplay
  let restartedPages: AgentStreamHistoryPage[]
  let oldCursorAnswers: string[]
  let warnings: string[]

  beforeAll(async () => {
    const path = join(directory, "rollout.jsonl")
    const inbox = join(directory, "inbox")
    await writeFile(path, rollout(lines))
    await keepDeliveries(inbox)
    const watching = viewer()
    try {
      await watching.watch()
      await watching.follow(path, inbox)
      live = shownByKey(watching.frames())
      replay = await watching.ask<AgentStreamReplay>(replayRequest)
      pages = await watching.pages(replay.earlier)
      await rename(path, `${path}.moved`)
      movedPages = await watching.pages(replay.earlier)
      await rename(`${path}.moved`, path)
      warnings = [...watching.warnings]
    } finally {
      await watching.stop()
    }
    const restarted = viewer()
    try {
      await restarted.follow(path, inbox)
      await restarted.watch()
      restartedReplay = await restarted.ask<AgentStreamReplay>(replayRequest)
      restarted.send(historyRequest(replay.earlier ?? ""), "_INBOX.old-cursor")
      restartedPages = await restarted.pages(restartedReplay.earlier)
      await settle()
      oldCursorAnswers = restarted.nats.repliesOn("_INBOX.old-cursor")
      warnings.push(...restarted.warnings)
    } finally {
      await restarted.stop()
    }
  }, 150_000)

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

  test("pages the same older rows from the file the follower holds once the rollout left its path", () => {
    expect(older(movedPages).map(keyOf)).toEqual(older(pages).map(keyOf))
    expect(older(movedPages).map(shown)).toEqual(older(pages).map(shown))
  })

  test("brings each kind of the committed rollout only in a page", () => {
    const paged = new Set(older(pages).map(keyOf))
    const committed = [...live.keys()].filter(
      (key) => !key.startsWith("padding-") && !key.startsWith("e:large-"),
    )
    expect(committed.filter((key) => !paged.has(key))).toEqual([])
    for (const key of [
      "e:msg_01a1d759-e45d-7e00-b915-a27f84684ee4:0",
      "e:user-bundle:1",
      "inbox-wrapper:0",
      "e:inbox-wrapper:1",
      "idle-dispatch",
      "e:idle-envoy",
      "fc_20",
      "t:call_20",
      "e:local-image-unread-input:1",
      "e:local-audio-format-input:1",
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
    expect(rows(restartedReplay.frames).map(shown)).toEqual(rows(replay.frames).map(shown))
    expect(restartedPages.map((page) => rows(page.frames).map(shown))).toEqual(
      pages.map((page) => rows(page.frames).map(shown)),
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

  test("keeps each row's kind on its page, after a restart too", () => {
    for (const read of [pages, restartedPages]) {
      const paged = new Map(older(read).map((frame): [string, RowFrame] => [keyOf(frame), frame]))
      const kindOf = (key: string) => {
        const frame = paged.get(key)
        return frame?.kind === "message" ? (frame.message.eventKind ?? null) : "missing"
      }
      expect(
        [
          "e:msg_01a1d759-e45d-7e00-b915-a27f84684ee4:0",
          "e:user-bundle:1",
          "e:local-image-unread-input:1",
          "e:codex-line-65",
          "e:idle-envoy",
          "e:realtime-delegation",
        ].map((key) => [key, kindOf(key)]),
      ).toEqual([
        ["e:msg_01a1d759-e45d-7e00-b915-a27f84684ee4:0", "notice"],
        ["e:user-bundle:1", "notice"],
        ["e:local-image-unread-input:1", "notice"],
        ["e:codex-line-65", "compaction"],
        ["e:idle-envoy", null],
        ["e:realtime-delegation", null],
      ])
    }
  })
})

test("a Codex turn that failed shows one notice with Codex's own error words, live, after a restart and on a page of earlier turns, and a turn that completed shows none", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const inbox = join(directory, "inbox")
  const words =
    '{"error":{"message":"the provider refused the turn","type":"invalid_request_error"}}'
  const ended = (ordinal: number, turnId: string, error?: object) =>
    JSON.stringify({
      ordinal,
      payload: { turn_id: turnId, type: "task_complete", ...(error && { error }) },
      timestamp: new Date(AFTER_KINDS - 10 + ordinal).toISOString(),
      type: "event_msg",
    })
  await writeFile(
    path,
    rollout([
      ended(1, "clean"),
      ended(2, "refused", { codex_error_info: "other", message: words }),
      ...padding(AGENT_STREAM_LIMITS.historyMessages + 5),
    ]),
  )
  const notice = {
    eventKind: "notice",
    id: "e:codex-line-2",
    parts: [
      { text: `Codex reply failed${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`, type: "text" },
      { text: words, type: "text" },
    ],
  }
  const failures = (frames: readonly RowFrame[]) =>
    frames.filter((frame) => frame.kind === "message" && frame.message.id.startsWith("e:"))
  const read = async () => {
    const host = viewer()
    try {
      await host.watch()
      await host.follow(path, inbox)
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      return {
        live: failures(rows(host.frames())),
        paged: failures(older(await host.pages(replay.earlier))),
        replayed: failures(rows(replay.frames)),
      }
    } finally {
      await host.stop()
    }
  }
  for (const seen of [await read(), await read()]) {
    expect(seen.live).toHaveLength(1)
    expect(seen.live[0]).toMatchObject({ kind: "message", message: notice })
    expect(seen.replayed).toEqual([])
    expect(seen.paged).toHaveLength(1)
    expect(seen.paged[0]).toMatchObject({ kind: "message", message: notice })
  }
})

test("brings in one page the rows a replay's byte budget leaves out, from the rows its ring holds", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const inbox = join(directory, "inbox")
  await writeFile(path, rollout([...kinds, ...LARGE.map((name, index) => large(name, index))]))
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, inbox)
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

function codexFixture(name: string): string[] {
  return readFileSync(join(FIXTURES, name), "utf8").trimEnd().split("\n")
}

function isErrorOf(shownRows: ReadonlyMap<string, unknown>, key: string): unknown {
  return (shownRows.get(key) as { isError?: unknown } | undefined)?.isError
}

async function liveRows(lines: readonly string[]): Promise<Map<string, unknown>> {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(lines))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, join(directory, "inbox"))
    return shownByKey(host.frames())
  } finally {
    await host.stop()
  }
}

test("a call Codex records as failed says failed live and on a page of earlier turns, whether Codex records it before or after the result, and a later result of it stays failed", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const response = (index: number, payload: object): string =>
    JSON.stringify({
      payload,
      timestamp: new Date(Date.parse("2026-12-28T22:23:03.000Z") + index).toISOString(),
      type: "response_item",
    })
  const script = [
    response(0, {
      call_id: "exec_fail",
      input: "text(missing)",
      name: "exec",
      type: "custom_tool_call",
    }),
    response(1, {
      call_id: "exec_fail",
      output: [{ text: "Script failed\nWall time 0.1 seconds\nOutput:\n", type: "input_text" }],
      type: "custom_tool_call_output",
    }),
    response(2, {
      call_id: "exec_fail",
      output: [{ text: "progress from notify()", type: "input_text" }],
      type: "custom_tool_call_output",
    }),
  ]
  await writeFile(
    path,
    rollout([
      ...codexFixture("failed-calls-0.174.0.jsonl"),
      ...codexFixture("late-failures-0.174.0.jsonl"),
      ...script,
      ...LARGE.map((name, index) => large(name, index)),
      ...padding(450, LARGE.length),
    ]),
  )
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, join(directory, "inbox"))
    const live = shownByKey(host.frames())
    const calls = [
      "t:shell_fail",
      "t:shell_missing",
      "t:mcp_fail",
      "t:outlives_first_result",
      "t:child_holds_output_0",
      "t:exec_fail",
      "t:shell_ok",
      "t:ok_wait",
    ]
    const states = (frames: readonly RowFrame[]): string[] => {
      const byKey = new Map(frames.map((frame): [string, RowFrame] => [keyOf(frame), frame]))
      return calls.map((key) => {
        const frame = byKey.get(key)
        if (frame?.kind !== "tool-result") return "missing"
        return frame.result.status ?? (frame.result.isError ? "failed" : "completed")
      })
    }
    const failed = ["failed", "failed", "failed", "failed", "failed", "failed"]
    expect(states(rows(host.frames()))).toEqual([...failed, "completed", "completed"])
    expect(live.get("t:exec_fail")).toMatchObject({ output: "progress from notify()" })
    const late = rows(host.frames())
      .filter((frame) => keyOf(frame) === "t:outlives_first_result")
      .map((frame) => shown(frame) as { readonly at: unknown; readonly status: unknown })
    expect(late.map(({ status }) => status)).toEqual(["in_progress", "failed"])
    expect(late[1]?.at).toBe(late[0]?.at)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const pages = await host.pages(replay.earlier)
    const paged = older(pages).map(keyOf)
    expect(calls.filter((key) => !paged.includes(key))).toEqual([])
    const all = [...older(pages), ...rows(replay.frames)]
    expect(states(older(pages))).toEqual([...failed, "completed", "completed"])
    expect(all.map(keyOf)).toEqual([...live.keys()])
    expect(all.map(withoutToolFields).map(shown)).toEqual([
      ...shownByKey(host.frames().map(withoutToolFields)).values(),
    ])
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

const RUNNING_OUTPUT =
  "Chunk ID: dcd743\nWall time: 0.3017 seconds\nProcess running with session ID 67591\nOriginal token count: 0\nOutput:\n"
const FAILED_OUTPUT =
  "Chunk ID: b1e6b5\nWall time: 0.5537 seconds\nProcess exited with code 3\nOriginal token count: 1\nOutput:\n"

function lateFailure(
  laterCalls: number,
  sentAgain: boolean,
  firstOutput = RUNNING_OUTPUT,
): string[] {
  let index = 0
  const line = (type: string, payload: object): string =>
    JSON.stringify({ payload, timestamp: new Date(AFTER_KINDS + index++).toISOString(), type })
  const call = (callId: string, cmd: string): string =>
    line("response_item", {
      arguments: JSON.stringify({ cmd }),
      call_id: callId,
      name: "exec_command",
      type: "function_call",
    })
  const output = (callId: string, text: string): string =>
    line("response_item", { call_id: callId, output: text, type: "function_call_output" })
  const quick = (count: number, from: number): string[] =>
    Array.from({ length: count }, (_, offset) => {
      const callId = `ok_${from + offset}`
      return [call(callId, "true"), output(callId, "Process exited with code 0\nOutput:\n")]
    }).flat()
  return [
    call("background", "make test"),
    output("background", firstOutput),
    ...quick(laterCalls, 0),
    ...(sentAgain
      ? [output("background", `${firstOutput}still going\n`), ...quick(10, laterCalls)]
      : []),
    line("event_msg", {
      item: { exit_code: 2, id: "background", status: "failed", type: "CommandExecution" },
      type: "item_completed",
    }),
  ]
}

test("a result drawn again after its row left the replay's window keeps its place, and every earlier row stays in the pages", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(lateFailure(300, true)))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, join(directory, "inbox"))
    const live = shownByKey(host.frames())
    const drawn = rows(host.frames())
      .filter((frame) => keyOf(frame) === "t:background")
      .map(
        (frame) =>
          shown(frame) as {
            readonly at: unknown
            readonly status: unknown
            readonly output: unknown
          },
      )
    expect(drawn.map(({ status }) => status)).toEqual(["in_progress", "in_progress", "failed"])
    expect(new Set(drawn.map(({ at }) => at)).size).toBe(1)
    expect(drawn.at(-1)?.output).toContain("still going")
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const pages = await host.pages(replay.earlier)
    const all = [...older(pages), ...rows(replay.frames)]
    expect(all.map(keyOf)).toEqual([...live.keys()])
    expect(all.map(withoutToolFields).map(shown)).toEqual([
      ...shownByKey(host.frames().map(withoutToolFields)).values(),
    ])
    const described = all.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) =>
            part.type === "tool-call" ? [[part.toolCallId, part.kind]] : [],
          )
        : [],
    )
    expect(described.at(0)).toEqual(["background", "execute"])
    expect(described.every(([, kind]) => kind === "execute")).toBe(true)
    expect(described.length).toBeLessThan(CODEX_CALLS_KEPT)
    expect(described.at(-1)).toEqual(["ok_309", "execute"])
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

function backgroundDraws(frames: readonly AgentStreamFrame[]) {
  return frames.flatMap((frame) =>
    frame.kind === "tool-result" && frame.result.toolCallId === "background" ? [frame.result] : [],
  )
}

test("a result that says its process exited, drawn again, counts the later results from its last draw, not its first", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(lateFailure(505, true, FAILED_OUTPUT)))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, join(directory, "inbox"))
    const drawn = backgroundDraws(host.frames()).map(({ isError }) => isError)
    expect(drawn).toEqual([false, false, true])
  } finally {
    await host.stop()
  }
})

test("a result longer than a frame shows is cut the same way when its failure comes later, live and on a page of earlier turns", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const long = `${FAILED_OUTPUT}${"y".repeat(AGENT_STREAM_LIMITS.toolChars)}`
  const cut = capAgentStreamText(long, AGENT_STREAM_LIMITS.toolChars)
  expect(cut.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true)
  await writeFile(path, rollout(lateFailure(300, false, long)))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, join(directory, "inbox"))
    const live = shownByKey(host.frames())
    const drawn = backgroundDraws(host.frames()).map(({ isError, output }) => [isError, output])
    expect(drawn).toEqual([
      [false, cut],
      [true, cut],
    ])
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const pages = await host.pages(replay.earlier)
    expect(older(pages).map(keyOf)).toContain("t:background")
    const all = [...older(pages), ...rows(replay.frames)]
    expect(all.map(keyOf)).toEqual([...live.keys()])
    expect(all.map(withoutToolFields).map(shown)).toEqual([
      ...shownByKey(host.frames().map(withoutToolFields)).values(),
    ])
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

describe("a Codex command that runs on in the background", () => {
  const CALL = "background"
  const EXITED =
    "Chunk ID: fd0a13\nWall time: 0.0006 seconds\nProcess exited with code 0\nOriginal token count: 0\nOutput:\n"
  const ANSWERED = AFTER_KINDS + 1
  const ENDED = AFTER_KINDS + 60_000
  const RECORDED = ENDED + 1
  const GONE = RECORDED + 1_000
  const LATER_RESULTS = 600
  const line = (at: number, type: string, payload: object): string =>
    JSON.stringify({ payload, timestamp: new Date(at).toISOString(), type })
  const call = (at: number, callId: string, name: string, args: object): string =>
    line(at, "response_item", {
      arguments: JSON.stringify(args),
      call_id: callId,
      name,
      type: "function_call",
    })
  const output = (at: number, callId: string, text: string): string =>
    line(at, "response_item", { call_id: callId, output: text, type: "function_call_output" })
  const started = [
    call(AFTER_KINDS, CALL, "exec_command", { cmd: "sleep 60; exit 4", yield_time_ms: 300 }),
    output(ANSWERED, CALL, RUNNING_OUTPUT),
  ]
  const later = Array.from({ length: LATER_RESULTS }, (_, index) => [
    call(ANSWERED + 1 + 2 * index, `ok_${index}`, "exec_command", { cmd: "true" }),
    output(ANSWERED + 2 + 2 * index, `ok_${index}`, EXITED),
  ]).flat()
  const ended = (exitCode: number): string =>
    line(RECORDED, "event_msg", {
      completed_at_ms: ENDED,
      item: {
        aggregated_output: "",
        command: ["/bin/bash", "-lc", "sleep 60; exit 4"],
        exit_code: exitCode,
        id: CALL,
        process_id: "67591",
        source: "unified_exec_startup",
        status: exitCode === 0 ? "completed" : "failed",
        type: "CommandExecution",
      },
      started_at_ms: ANSWERED - 300,
      type: "item_completed",
    })
  type Cell = readonly unknown[]
  const state = ({ result }: Extract<AgentStreamFrame, { kind: "tool-result" }>): Cell =>
    result.status === "completed" || result.status === "failed"
      ? [result.status, result.endedAt]
      : [result.status]
  const results = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) =>
      frame.kind === "tool-result" && frame.result.toolCallId === CALL ? [frame] : [],
    )
  const once = (frames: readonly AgentStreamFrame[]): Cell => {
    const [only, ...more] = results(frames)
    return only !== undefined && more.length === 0
      ? state(only)
      : [`${results(frames).length} results`]
  }
  const newest = (frames: readonly AgentStreamFrame[]): Cell => {
    const last = results(frames)
      .sort((left, right) => left.seq - right.seq)
      .at(-1)
    return last === undefined ? ["none"] : state(last)
  }
  const walk = async (host: {
    readonly ask: <T>(body: object) => Promise<T>
    readonly pages: (before: string | null | undefined) => Promise<AgentStreamHistoryPage[]>
  }): Promise<AgentStreamFrame[]> => {
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    return [...older(await host.pages(replay.earlier)), ...rows(replay.frames)]
  }

  test("reads running until Codex records its end, then one state and the process's end time, in the ring or out of it, seen from the start or only after the end, live, in a replay with its earlier pages, after a restart of the plugin and after a restart of Codex", async () => {
    const sources = [
      {
        end: [ended(0)],
        name: "completed",
        shown: ["completed", ENDED],
        gone: ["completed", ENDED],
      },
      { end: [ended(4)], name: "failed", shown: ["failed", ENDED], gone: ["failed", ENDED] },
      { end: [], name: "no end", shown: ["in_progress"], gone: ["incomplete"] },
    ] as const
    const read: unknown[] = []
    const expected: unknown[] = []
    for (const source of sources) {
      for (const dropped of [false, true]) {
        for (const watching of [true, false]) {
          const directory = directories()
          const path = join(directory, "rollout.jsonl")
          const inbox = join(directory, "inbox")
          const before = [...started, ...(dropped ? later : [])]
          await writeFile(path, rollout(watching ? before : [...before, ...source.end]))
          const cells: Record<string, Cell> = {}
          const warnings: string[] = []
          const host = viewer()
          try {
            if (watching) {
              await host.watch()
              await host.follow(path, inbox)
              if (source.end.length > 0) await appendFile(path, rollout(source.end))
              await host.read()
            } else {
              await host.follow(path, inbox)
              await host.watch()
            }
            const first = watching ? [] : await walk(host)
            cells["live"] = newest([...first, ...host.frames()])
            cells["replay"] = once(await walk(host))
            warnings.push(...host.warnings)
          } finally {
            await host.stop()
          }
          for (const [cell, startedAt] of [
            ["plugin restart", undefined],
            ["Codex restart", GONE],
          ] as const) {
            const again = viewer(startedAt)
            try {
              await again.follow(path, inbox)
              await again.watch()
              cells[cell] = once(await walk(again))
              warnings.push(...again.warnings)
            } finally {
              await again.stop()
            }
          }
          const where = [source.name, dropped ? "dropped" : "in ring", watching ? "seen" : "cold"]
          read.push([...where, cells, warnings])
          expected.push([
            ...where,
            {
              "Codex restart": source.gone,
              live: source.shown,
              "plugin restart": source.shown,
              replay: source.shown,
            },
            [],
          ])
        }
      }
    }
    expect(read).toEqual(expected)
  })

  test("reads incomplete at the end of the session it runs in, with that time, then the end Codex records after it; a move to another session and back ends nothing", async () => {
    const STOPPED = ANSWERED + 30_000
    const shownAt = (frames: readonly AgentStreamFrame[]): Cell => {
      const last = results(frames)
        .sort((left, right) => left.seq - right.seq)
        .at(-1)
      if (last === undefined) return ["none"]
      const { endedAt, status } = last.result
      return status === "in_progress" ? [status] : [status, endedAt]
    }
    const restarted = async (path: string, inbox: string): Promise<Cell> => {
      const again = viewer(NOW)
      try {
        await again.follow(path, inbox)
        await again.watch()
        return shownAt(await walk(again))
      } finally {
        await again.stop()
      }
    }
    const read: Record<string, Cell[]> = {}
    for (const end of ["stop", "move and back"] as const) {
      const directory = directories()
      const path = join(directory, "rollout.jsonl")
      const inbox = join(directory, "inbox")
      await writeFile(path, rollout(started))
      const cells: Cell[] = []
      const host = viewer(NOW, STOPPED)
      try {
        await host.watch()
        await host.follow(path, inbox)
        cells.push(shownAt(host.frames()))
        if (end === "move and back") {
          host.stream.rebind(MOVED)
          cells.push(shownAt(host.frames()))
          host.stream.rebind(SESSION)
          await host.follow(path, inbox)
          await host.watch()
          cells.push(shownAt(await walk(host)))
          await appendFile(path, rollout([ended(4)]))
          await host.read()
          cells.push(shownAt(await walk(host)))
        }
      } finally {
        await host.stop()
      }
      if (end === "stop") {
        cells.push(shownAt(host.frames()))
        cells.push(await restarted(path, inbox))
        await appendFile(path, rollout([ended(4)]))
        cells.push(await restarted(path, inbox))
      }
      read[end] = cells
    }
    expect(read).toEqual({
      "move and back": [["in_progress"], ["in_progress"], ["in_progress"], ["failed", ENDED]],
      stop: [["in_progress"], ["incomplete", STOPPED], ["in_progress"], ["failed", ENDED]],
    })
  })

  test("keeps the end that Codex recorded before the session stopped, read by then or not", async () => {
    const shown: Record<string, Cell> = {}
    for (const end of ["read", "unread"] as const) {
      const directory = directories()
      const path = join(directory, "rollout.jsonl")
      await writeFile(path, rollout(started))
      const host = viewer(NOW, RECORDED + 1_000)
      try {
        await host.watch()
        await host.follow(path, join(directory, "inbox"))
        appendFileSync(path, rollout([ended(4)]))
        if (end === "read") await host.read()
      } finally {
        await host.stop()
      }
      const last = results(host.frames()).at(-1)?.result
      shown[end] = [last?.status, last?.endedAt]
    }
    expect(shown).toEqual({ read: ["failed", ENDED], unread: ["failed", ENDED] })
  })

  test("a command that prints the words of a running process, and a write to a running process, read done at their result", async () => {
    const lines = [
      line(AFTER_KINDS, "event_msg", {
        item: {
          content: [{ text: RUNNING_OUTPUT, type: "text" }],
          id: "quoted-ask",
          type: "UserMessage",
        },
        type: "item_completed",
      }),
      call(AFTER_KINDS + 1, "printed", "exec_command", { cmd: "cat notes.txt" }),
      output(AFTER_KINDS + 2, "printed", `${EXITED}${RUNNING_OUTPUT}`),
      ...started,
      call(AFTER_KINDS + 3, "poll", "write_stdin", { chars: "", session_id: 67591 }),
      output(AFTER_KINDS + 4, "poll", RUNNING_OUTPUT),
    ]
    const live = await liveRows(lines)
    const statusOf = (key: string) => (live.get(key) as { status?: unknown } | undefined)?.status
    expect([statusOf("t:printed"), statusOf("t:poll"), statusOf(`t:${CALL}`)]).toEqual([
      "completed",
      "completed",
      "in_progress",
    ])
  })
})

describe("a Codex call whose turn ended with no result", () => {
  function endedTurns(): { readonly lines: string[]; readonly last: number } {
    let index = 0
    const line = (type: string, payload: object): string =>
      JSON.stringify({ payload, timestamp: new Date(AFTER_KINDS + index++).toISOString(), type })
    const call = (callId: string): string =>
      line("response_item", {
        arguments: JSON.stringify({ cmd: "sleep 100" }),
        call_id: callId,
        name: "exec_command",
        type: "function_call",
      })
    const output = (callId: string, text: string): string =>
      line("response_item", { call_id: callId, output: text, type: "function_call_output" })
    const started = (turn: string): string =>
      line("event_msg", { turn_id: turn, type: "task_started" })
    const ran = (callId: string, exitCode: number, words: string): string =>
      line("event_msg", {
        item: {
          aggregated_output: words,
          command: ["printf", "%s", words],
          exit_code: exitCode,
          id: callId,
          source: "unified_exec_startup",
          status: exitCode === 0 ? "completed" : "failed",
          type: "CommandExecution",
        },
        type: "item_completed",
      })
    const aborted = (turn: string): string =>
      line("event_msg", { reason: "interrupted", turn_id: turn, type: "turn_aborted" })
    const user = (id: string): string =>
      line("event_msg", {
        item: { content: [{ text: `Words ${id}`, type: "text" }], id, type: "UserMessage" },
        type: "item_completed",
      })
    const lines = [
      started("turn-cut"),
      user("ask-cut"),
      call("cut"),
      aborted("turn-cut"),
      started("turn-stopped"),
      user("ask-stopped"),
      call("stopped_after"),
      output("stopped_after", "aborted by user after 2.5s"),
      call("stopped_wall"),
      output("stopped_wall", "Wall time: 0.1 seconds\naborted by user"),
      call("stopped_before"),
      output("stopped_before", "aborted before dispatch"),
      call("stopped_then_ended"),
      output("stopped_then_ended", "Wall time: 0.1 seconds\naborted by user"),
      ran("stopped_then_ended", -1, ""),
      ran("printed_the_words", 0, "aborted before dispatch"),
      ran("printed_and_failed", 1, "aborted before dispatch"),
      call("done"),
      output("done", "Process exited with code 0\nOutput:\n"),
      line("event_msg", { turn_id: "turn-stopped", type: "task_complete" }),
      started("turn-after-a-kill"),
      user("ask-killed"),
      call("killed"),
      started("turn-runs"),
      user("ask-runs"),
      call("long"),
      call("side"),
      user("ask-mid-turn"),
    ]
    return { last: AFTER_KINDS + index - 1, lines }
  }

  function callStatuses(frames: readonly AgentStreamFrame[]): Record<string, string> {
    const calls = new Map<string, string>()
    const results = new Map<string, string>()
    for (const frame of frames) {
      if (frame.kind === "tool-result") {
        const { isError, status, toolCallId } = frame.result
        results.set(toolCallId, status ?? (isError ? "failed" : "completed"))
      }
      if (frame.kind !== "message") continue
      for (const part of frame.message.parts) {
        if (part.type === "tool-call") calls.set(part.toolCallId, part.status ?? "none")
      }
    }
    return Object.fromEntries([...calls].map(([id, status]) => [id, results.get(id) ?? status]))
  }

  const ENDED = {
    cut: "incomplete",
    done: "completed",
    killed: "incomplete",
    printed_and_failed: "failed",
    printed_the_words: "completed",
    stopped_after: "incomplete",
    stopped_before: "incomplete",
    stopped_then_ended: "incomplete",
    stopped_wall: "incomplete",
  }

  async function read(startedAt: number | undefined, lines: readonly string[]) {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    await writeFile(path, rollout(lines))
    const host = viewer(startedAt)
    try {
      await host.watch()
      await host.follow(path, join(directory, "inbox"))
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      const pages = await host.pages(replay.earlier)
      expect(host.warnings).toEqual([])
      return {
        live: callStatuses(host.frames()),
        paged: older(pages).map(keyOf),
        replayed: callStatuses([...older(pages), ...rows(replay.frames)]),
      }
    } finally {
      await host.stop()
    }
  }

  test("reads incomplete once Codex ended its turn, a stop cut it or a later turn began, live, in the replay and on a page of earlier turns, while two calls of the turn that runs stay open", async () => {
    const { lines } = endedTurns()
    const { live, paged, replayed } = await read(undefined, [...lines, ...padding(450, 100)])
    const expected = { ...ENDED, long: "none", side: "none" }
    expect(live).toEqual(expected)
    expect(paged).toEqual(expect.arrayContaining(["t:done", "ask-mid-turn"]))
    expect(replayed).toEqual(expected)
  })

  test("reads incomplete when the Codex process that ran it is gone, live and in the replay", async () => {
    const { last, lines } = endedTurns()
    const { live, replayed } = await read(last + 1, lines)
    const expected = { ...ENDED, long: "incomplete", side: "incomplete" }
    expect(live).toEqual(expected)
    expect(replayed).toEqual(expected)
  })

  test("stays open when a later Codex process runs its turn", async () => {
    const { last, lines } = endedTurns()
    const { live, replayed } = await read(last - 4, lines)
    const expected = { ...ENDED, long: "none", side: "none" }
    expect(live).toEqual(expected)
    expect(replayed).toEqual(expected)
  })
})

const HEAP_TEST =
  "the live view keeps no more of a result it may redraw as failed than a frame shows"

test(HEAP_TEST, async () => {
  if (process.env["CODEX_HEAP_TEST_ALONE"] === undefined) {
    const alone = Bun.spawn(
      [process.execPath, "test", "--timeout=60000", import.meta.path, "-t", HEAP_TEST],
      { env: { ...process.env, CODEX_HEAP_TEST_ALONE: "1" }, stderr: "pipe", stdout: "ignore" },
    )
    const report = await new Response(alone.stderr).text()
    expect(report).toContain(" 1 pass")
    expect(await alone.exited).toBe(0)
    return
  }
  const results = 200
  const chars = 400_000
  const held = async (failing: boolean): Promise<number> => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    let index = 0
    const line = (type: string, payload: object): string =>
      JSON.stringify({ payload, timestamp: new Date(AFTER_KINDS + index++).toISOString(), type })
    const lines = Array.from({ length: results }, (_, call) => {
      const callId = `big_${call}`
      return [
        line("response_item", {
          arguments: JSON.stringify({ cmd: "cat big" }),
          call_id: callId,
          name: "exec_command",
          type: "function_call",
        }),
        ...(failing
          ? [
              line("event_msg", {
                item: { exit_code: 1, id: callId, status: "failed", type: "CommandExecution" },
                type: "item_completed",
              }),
            ]
          : []),
        line("response_item", {
          call_id: callId,
          output: `${callId} `.padEnd(chars, "z"),
          type: "function_call_output",
        }),
      ]
    }).flat()
    await writeFile(path, rollout(lines))
    const host = viewer()
    try {
      await host.watch()
      await host.follow(path, join(directory, "inbox"))
      Bun.gc(true)
      return heapStats().heapSize
    } finally {
      await host.stop()
    }
  }
  const remembered = await held(false)
  const forgotten = await held(true)
  expect(remembered - forgotten).toBeLessThan((results * chars) / 8)
})

test("a command's failure among a turn's opening rows draws the turn's rows as they are drawn without it", async () => {
  const stamp = (ms: number): string => new Date(AFTER_KINDS + ms).toISOString()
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
        item: { id: "earlier_call", status: "failed", type: "CommandExecution" },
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
  const withFailure = await liveRows(lines)
  const withoutFailure = await liveRows(lines.filter((line) => !line.includes("CommandExecution")))
  expect(JSON.stringify([...withoutFailure.values()])).not.toContain("/srv/fixture-repo")
  expect([...withFailure.entries()]).toEqual([...withoutFailure.entries()])
})

test("a call's failure in one rollout does not reach a call of the same id in the next", async () => {
  const directory = directories()
  const failedFirst = join(directory, "failed.jsonl")
  const doneNext = join(directory, "done.jsonl")
  const recorded = codexFixture("failed-calls-0.174.0.jsonl")
  const callAndResult = (line: string): boolean =>
    line.includes('"call_id":"shell_fail"') && !line.includes("item_completed")
  await writeFile(failedFirst, rollout(recorded.filter((line) => line.includes("shell_fail"))))
  await writeFile(doneNext, rollout(recorded.filter(callAndResult)))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(failedFirst, join(directory, "inbox"))
    expect(isErrorOf(shownByKey(host.frames()), "t:shell_fail")).toBe(true)
    await host.follow(doneNext, join(directory, "inbox"))
    expect(isErrorOf(shownByKey(host.frames()), "t:shell_fail")).toBe(false)
  } finally {
    await host.stop()
  }
})

test("a failure in the next rollout redraws no result of the rollout before, and its record without a call there draws its own rows", async () => {
  const directory = directories()
  const doneFirst = join(directory, "done.jsonl")
  const failureNext = join(directory, "failure.jsonl")
  const shellFail = codexFixture("failed-calls-0.174.0.jsonl").filter((line) =>
    line.includes("shell_fail"),
  )
  await writeFile(doneFirst, rollout(shellFail.filter((line) => !line.includes("item_completed"))))
  await writeFile(failureNext, rollout(shellFail.filter((line) => line.includes("item_completed"))))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(doneFirst, join(directory, "inbox"))
    expect(isErrorOf(shownByKey(host.frames()), "t:shell_fail")).toBe(false)
    const before = host.frames().length
    await host.follow(failureNext, join(directory, "inbox"))
    const after = rows(host.frames().slice(before))
    expect(after.map(keyOf)).toEqual(["shell_fail", "t:shell_fail"])
    const result = after.find((frame) => frame.kind === "tool-result")
    expect(result?.kind === "tool-result" && result.result).toMatchObject({
      isError: true,
      output: "boom\n",
      toolName: "exec_command",
    })
  } finally {
    await host.stop()
  }
})

test("a result in the next rollout takes its place from that rollout, not from a call of the same id before", async () => {
  const directory = directories()
  const first = join(directory, "first.jsonl")
  const next = join(directory, "next.jsonl")
  const callAndResult = codexFixture("failed-calls-0.174.0.jsonl").filter(
    (line) => line.includes("shell_fail") && !line.includes("item_completed"),
  )
  const earlier = callAndResult.map((line, index) =>
    JSON.stringify({ ...JSON.parse(line), timestamp: new Date(AFTER_KINDS + index).toISOString() }),
  )
  await writeFile(first, rollout(callAndResult))
  await writeFile(next, rollout([...earlier, reply("after", earlier.length)]))
  const host = viewer()
  try {
    await host.watch()
    await host.follow(first, join(directory, "inbox"))
    await host.follow(next, join(directory, "inbox"))
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const placed = new Map(
      rows(replay.frames).map((frame): [string, unknown] => [
        keyOf(frame),
        frame.kind === "message" ? frame.message.at : frame.result.at,
      ]),
    )
    expect(placed.get("t:shell_fail")).toBe(AFTER_KINDS + 1)
    expect(placed.get("after")).toBe(AFTER_KINDS + 2)
  } finally {
    await host.stop()
  }
})

// If this test fails because it is brittle, delete it.
test.each([
  ["an interactive session", "cli"],
  ["a session codex exec started", "exec"],
  ["a rollout with no session_meta", undefined],
] as const)(
  "in %s, live, history and restarted history keep each delegation-shaped message's words, order and recorded sender",
  async (_label, source) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    const inbox = join(directory, "inbox")
    const block =
      " \n<realtime_delegation>\n  <input>Answer it.</input>\n  <transcript_delta>user: What changed — ✓?</transcript_delta>\n</realtime_delegation>\n "
    const queuedAt = 1_794_614_400_000
    const queueClientId = (ms: number): string => {
      const time = ms.toString(16).padStart(12, "0")
      return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
    }
    recordQueued(
      inbox,
      block,
      { content: block, dispatchMessageId: "delegation-send", eventId: "event-send" },
      queuedAt,
    )
    recordQueued(inbox, block, { content: block, eventId: "event-envoy" }, queuedAt + 1_000)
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
        ...padding(210),
      ]),
    )
    const drawn = async (watchFirst: boolean) => {
      const host = viewer()
      try {
        if (watchFirst) await host.watch()
        await host.follow(path, inbox)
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
  150_000,
)

test("a moved session pages only its own rollout, and a page asked of the session before never reaches it", async () => {
  const directory = directories()
  const before = join(directory, "before.jsonl")
  const after = join(directory, "after.jsonl")
  const inbox = join(directory, "inbox")
  await writeFile(before, rollout([...kinds, ...padding(210)]))
  await writeFile(
    after,
    rollout(Array.from({ length: 205 }, (_, index) => reply(`moved-${index}`, index))),
  )
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.follow(before, inbox)
    await host.watch()
    const old = await host.ask<AgentStreamReplay>(replayRequest)
    if (typeof old.earlier !== "string") throw new Error("the replay named no cursor")
    host.send(historyRequest(old.earlier), "_INBOX.late")
    host.stream.rebind(MOVED)
    await host.follow(after, join(directory, "moved-inbox"))
    await host.watch(MOVED)
    const replay = await host.ask<AgentStreamReplay>(replayRequest, MOVED)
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

const changes: readonly (readonly [
  string,
  (path: string, followerRead: () => Promise<void>) => Promise<void>,
  string,
])[] = [
  [
    "written over",
    async (path) => {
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
    async (path, followerRead) => {
      await writeFile(`${path}.next`, await readFile(path))
      await rename(`${path}.next`, path)
      await followerRead()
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
    const inbox = join(directory, "inbox")
    await writeFile(path, rollout([...kinds, ...padding(210)]))
    await keepDeliveries(inbox)
    const host = viewer()
    try {
      await host.follow(path, inbox)
      await host.watch()
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      if (typeof replay.earlier !== "string") throw new Error("the replay named no cursor")
      await change(path, host.read)
      host.send(historyRequest(replay.earlier), "_INBOX.changed")
      const refusal = await until("the page's refusal", () =>
        host.warnings.find((warning) => warning.includes("was refused")),
      )
      expect(refusal).toContain(reason)
      await settle()
      expect(host.nats.repliesOn("_INBOX.changed")).toEqual([])
    } finally {
      await host.stop()
    }
  },
  150_000,
)

test("a person's own codex queue is the person's when its line was written while a follower ran, also in a later read, and names no sender when none ran", async () => {
  const directory = directories()
  const inboxDirectory = join(directory, "inbox")
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, "")
  const queuedAt = (time: number) => {
    const line = JSON.stringify({
      payload: {
        item: {
          client_id: Bun.randomUUIDv7("hex", time),
          content: [{ text: "Ship it.", text_elements: [], type: "text" }],
          id: "queued",
          type: "UserMessage",
        },
        type: "item_completed",
      },
      timestamp: new Date(time).toISOString(),
      type: "event_msg",
    })
    return transcriptReader(inboxDeliveries(inboxDirectory))(line).map(({ kind }) => kind)
  }
  const before = Date.now() - 1
  expect(queuedAt(before)).toEqual(["event"])
  const warnings: string[] = []
  const follower = followRollout({
    inboxDirectory,
    path,
    pollMs: 20,
    stream: undefined,
    warn: (text) => warnings.push(text),
  })
  const during = await until("a millisecond after the start", () =>
    queuedAt(Date.now())[0] === "user" ? Date.now() : undefined,
  )
  expect(queuedAt(before)).toEqual(["event"])
  await until("a millisecond after that line", () => Date.now() > during)
  follower.stop()
  follower.stop()
  expect(queuedAt(during)).toEqual(["user"])
  expect(queuedAt(Date.now() + 60_000)).toEqual(["event"])
  expect(warnings).toEqual([])
})

test("a follower that starts or stops after the plugin's state directory was removed does not make it again", async () => {
  const directory = directories()
  const state = join(directory, "state")
  const inboxDirectory = codexInboxDirectory(state, "thread-1")
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, "")
  await mkdir(state)
  const warned: string[] = []
  const follow = () =>
    followRollout({
      inboxDirectory,
      path,
      pollMs: 20,
      stream: undefined,
      warn: (text) => warned.push(text),
    })
  const first = follow()
  expect(await readdir(join(inboxDirectory, "following"))).toHaveLength(1)
  await rename(state, join(directory, "removed"))
  first.stop()
  expect(existsSync(state)).toBe(false)
  expect(warned).toEqual([])
  const second = follow()
  second.stop()
  expect(existsSync(state)).toBe(false)
  expect(warned).toEqual([
    expect.stringContaining("the times of following a Codex session are not recorded"),
  ])
})

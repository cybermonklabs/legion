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
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  UNKNOWN_TRANSCRIPT_SOURCES,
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
  inboxContext,
  putInbox,
  recordQueued,
  takeInbox,
} from "../src/codex/codex-inbox"
import type { TranscriptFollower } from "../src/codex/codex-transcript"
import { historyRequest, replayRequest, settle, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"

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

function viewer() {
  const nats = new FakeNats()
  const warnings: string[] = []
  const warn = (text: string): void => {
    warnings.push(text)
  }
  const stream = startCodexAgentStream({
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
    connection: nats,
    now: () => NOW,
    sessionId: SESSION,
    warn,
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
      follower?.stop()
      stream.stop()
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

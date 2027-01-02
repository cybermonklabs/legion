import { describe, expect, jest, spyOn, test } from "bun:test"
import { readFileSync } from "node:fs"
import { appendFile, mkdir, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPart,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  type TranscriptSources,
} from "@legion/contracts"
import type { AgentStreamHistorySource } from "@legion/pi-shared/agent-stream"
import { AgentStreamChildren } from "@legion/pi-shared/agent-stream-children"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { followCodexChild } from "../src/codex/codex-child-rollouts"
import { CodexRollout, followRollout } from "../src/codex/codex-history"
import { CodexSubagentRollouts } from "../src/codex/codex-subagent-rollouts"
import type { TranscriptFollower } from "../src/codex/codex-transcript"
import { historyRequest, replayRequest, settle, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"

const SESSION = "codex-subagent-pages"
const NOW = Date.parse("2026-12-29T20:00:00.000Z")
const SOURCES: TranscriptSources = { kind: "sessions", sessions: ["parent-of-the-session"] }
const CHILD_SOURCES: TranscriptSources = { kind: "sessions", sessions: ["parent-of-the-subagent"] }
const FIXTURES = join(import.meta.dir, "fixtures", "codex")
const NESTED = "work-0.174.0-nested"
const CHILD = "01a2c361-77c1-7000-8000-000000000008"
const GRANDCHILD = "01a2c361-7908-7000-8000-000000000012"
const MAX_PAGES = 10
const INHERITED_LINES = 5

const directories = temporaryDirectories("codex-subagent-pages-")

function lines(name: string): string[] {
  return readFileSync(join(FIXTURES, name), "utf8").trimEnd().split("\n")
}

function body(rows: readonly string[]): string {
  return `${rows.join("\n")}\n`
}

function own(child: readonly string[]): string[] {
  return [...child.slice(0, 1), ...child.slice(1 + INHERITED_LINES)]
}

interface Where {
  readonly path: string
  readonly codexHome: string
  readonly inboxDirectory: string
}

function childFile(where: Where, id: string, extension = ".jsonl"): string {
  return join(
    where.codexHome,
    "sessions",
    "2026",
    "12",
    "29",
    `rollout-2026-12-29T19-57-54-${id}${extension}`,
  )
}

async function recorded(children: ReadonlyMap<string, string>): Promise<Where> {
  const directory = directories()
  const where = {
    codexHome: join(directory, "home"),
    inboxDirectory: join(directory, "inbox"),
    path: join(directory, "rollout.jsonl"),
  }
  await mkdir(join(where.codexHome, "sessions", "2026", "12", "29"), { recursive: true })
  await mkdir(where.inboxDirectory)
  await writeFile(where.path, body(lines(`${NESTED}.jsonl`)))
  for (const [id, text] of children) await writeFile(childFile(where, id), text)
  return where
}

function nested(): Map<string, string> {
  return new Map(
    [CHILD, GRANDCHILD].map((id) => [id, body(lines(`${NESTED}/${id}.jsonl`))] as const),
  )
}

function padded(child: readonly string[], count: number): string[] {
  const ended = child.findLastIndex((line) => line.includes('"task_complete"'))
  const words = Array.from({ length: count }, (_, index) =>
    JSON.stringify({
      ordinal: 1_000 + index,
      payload: {
        content: [{ text: `Child note ${index}.`, type: "output_text" }],
        id: `msg_child_note_${index}`,
        role: "assistant",
        type: "message",
      },
      timestamp: new Date(Date.parse("2026-12-29T19:57:55.300Z") + index).toISOString(),
      type: "response_item",
    }),
  )
  return [...child.slice(0, ended), ...words, ...child.slice(ended)]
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
  if (frame.kind === "message") return frame.message
  const { view, ...withoutJoinedChildren } = frame.result
  return view?.kind === "subagent" ? withoutJoinedChildren : frame.result
}

function older(pages: readonly AgentStreamHistoryPage[]): RowFrame[] {
  return pages.toReversed().flatMap((page) => rows(page.frames))
}

function host(where: Where) {
  const nats = new FakeNats()
  const warnings: string[] = []
  const warn = (text: string): void => void warnings.push(text)
  let found = false
  let holds = 0
  const stream = startCodexAgentStream({
    connection: nats,
    followChild: (id, options) =>
      followCodexChild(id, {
        ...options,
        found: (path) => {
          options.found?.(path)
          found = true
        },
        hold: () => {
          const release = options.hold()
          holds += 1
          return () => {
            release()
            holds -= 1
          }
        },
        pollMs: 20,
      }),
    now: () => NOW,
    sessionId: SESSION,
    transcriptSources: (_session, rollout) => (rollout === where.path ? SOURCES : CHILD_SOURCES),
    warn,
  })
  let follower: TranscriptFollower | undefined
  let asked = 0
  let session = SESSION
  const frames = (): AgentStreamFrame[] =>
    nats.published
      .filter((entry) => entry.subject === agentStreamFramesSubject(session))
      .map((entry) => JSON.parse(new TextDecoder().decode(entry.data)))
  const subagents = () => frames().findLast((frame) => frame.kind === "subagents")
  const send = (before: string): string => {
    asked += 1
    const reply = `_INBOX.${asked}`
    nats.emit(agentStreamControlSubject(session), JSON.stringify(historyRequest(before)), reply)
    return reply
  }
  const ask = async (before: string): Promise<AgentStreamHistoryPage> => {
    const reply = send(before)
    return JSON.parse(await until(`the answer on ${reply}`, () => nats.repliesOn(reply)[0]))
  }
  const pages = async (cursor: string): Promise<AgentStreamHistoryPage[]> => {
    const read: AgentStreamHistoryPage[] = []
    for (let before: string | undefined = cursor; before !== undefined; ) {
      if (read.length === MAX_PAGES) throw new Error(`more than ${MAX_PAGES} pages`)
      const page = await ask(before)
      read.push(page)
      before = page.earlier ?? undefined
    }
    return read
  }
  const view = async (): Promise<void> => {
    nats.emit(agentStreamControlSubject(session), JSON.stringify(watchRequest))
    await until("a viewer watches", () => frames().some((frame) => frame.kind === "settings"))
  }
  const follow = async (): Promise<void> => {
    follower?.stop()
    const following = followRollout({ ...where, pollMs: 20, stream, warn })
    follower = following
    await following.read()
  }
  return {
    nats,
    warnings,
    subagentRead: () => found && holds === 0,
    frames,
    subagents,
    send,
    view,
    follow,
    async watch(): Promise<void> {
      await view()
      await follow()
    },
    async cursor(id: string, unlike?: string): Promise<string> {
      return until(`a cursor for ${id}`, () => {
        const frame = subagents()
        if (frame?.kind !== "subagents") return undefined
        const cursor = frame.subagents.find((subagent) => subagent.id === id)?.transcriptCursor
        return cursor === unlike ? undefined : cursor
      })
    },
    pages,
    async replay(): Promise<AgentStreamReplay> {
      asked += 1
      const reply = `_INBOX.${asked}`
      nats.emit(agentStreamControlSubject(session), JSON.stringify(replayRequest), reply)
      return JSON.parse(await until(`the replay on ${reply}`, () => nats.repliesOn(reply)[0]))
    },
    rebind(next: string): void {
      follower?.stop()
      stream.rebind(next)
      session = next
    },
    async silent(before: string, answered: string): Promise<string[]> {
      const reply = send(before)
      await pages(answered)
      await settle()
      return nats.repliesOn(reply)
    },
    async stop(): Promise<void> {
      follower?.stop()
      stream.stop()
      await nats.close()
    },
  }
}

async function liveAsSession(text: string): Promise<RowFrame[]> {
  const directory = directories()
  const where = {
    codexHome: join(directory, "home"),
    inboxDirectory: join(directory, "inbox"),
    path: join(directory, "rollout.jsonl"),
  }
  await mkdir(where.inboxDirectory)
  await writeFile(where.path, text)
  const session = host(where)
  try {
    await session.watch()
    return rows(session.frames())
  } finally {
    await session.stop()
  }
}

async function drawnAsSession(text: string): Promise<Map<string, unknown>> {
  return new Map((await ownPage(text)).map((frame) => [keyOf(frame), shown(frame)] as const))
}

describe("a Codex subagent's own pages", () => {
  test("a listed subagent whose rollout the host finds carries a cursor, and its pages hold the rows the session's own page draws from that rollout, newest page first, while it runs, after it ends and from a restarted host", async () => {
    const child = padded(lines(`${NESTED}/${CHILD}.jsonl`), 260)
    const cut = child.findIndex((line) => line.includes("msg_child_note_130"))
    const partial = child[cut] ?? ""
    const where = await recorded(
      new Map([[CHILD, `${body(child.slice(0, cut))}${partial.slice(0, 40)}`]]),
    )
    const running = await drawnAsSession(body(own(child.slice(0, cut))))
    const ended = await drawnAsSession(body(own(child)))
    expect(ended.size).toBeGreaterThan(AGENT_STREAM_LIMITS.historyMessages)

    const first = host(where)
    let cursor: string
    try {
      await first.watch()
      cursor = await first.cursor(CHILD)
      const whileRunning = await first.pages(cursor)
      expect(older(whileRunning).map(keyOf)).toEqual([...running.keys()])
      expect(older(whileRunning).map(shown)).toEqual([...running.values()])

      await appendFile(
        childFile(where, CHILD),
        `${partial.slice(40)}\n${body(child.slice(cut + 1))}`,
      )
      const afterEnd = await first.pages(cursor)
      expect(afterEnd.length).toBeGreaterThan(1)
      expect(
        rows(afterEnd[0]?.frames ?? [])
          .map(keyOf)
          .at(-1),
      ).toBe([...ended.keys()].at(-1))
      for (const page of afterEnd) {
        expect(rows(page.frames).length).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyMessages)
        expect(Buffer.byteLength(JSON.stringify(page.frames))).toBeLessThanOrEqual(
          AGENT_STREAM_LIMITS.historyBytes,
        )
        expect(page.session_id).toBe(SESSION)
        expect(page.transcriptSources).toEqual(CHILD_SOURCES)
      }
      expect(older(afterEnd).map(keyOf)).toEqual([...ended.keys()])
      expect(older(afterEnd).map(shown)).toEqual([...ended.values()])
      expect(first.warnings).toEqual([])
    } finally {
      await first.stop()
    }

    const restarted = host(where)
    try {
      await restarted.watch()
      const again = await restarted.cursor(CHILD)
      expect(again).not.toBe(cursor)
      expect(await restarted.silent(cursor, again)).toEqual([])
      const pages = await restarted.pages(again)
      expect(older(pages).map(keyOf)).toEqual([...ended.keys()])
    } finally {
      await restarted.stop()
    }
  }, 60_000)

  test("a cursor this host did not mint, a later page's cursor whose position was changed, or a cursor of the session before a rebind answers nothing", async () => {
    const where = await recorded(nested())
    const session = host(where)
    try {
      await session.watch()
      const cursor = await session.cursor(CHILD)
      expect(await session.silent("child.AAAAAAAAAAAAAAAAAAAAAA", cursor)).toEqual([])
      const forged = `${cursor}.${Buffer.from("forged").toString("base64url")}`
      expect(await session.silent(forged, cursor)).toEqual([])

      session.rebind("codex-subagent-pages-next")
      await session.watch()
      const next = await session.cursor(CHILD)
      expect(next).not.toBe(cursor)
      expect(await session.silent(cursor, next)).toEqual([])
    } finally {
      await session.stop()
    }
  })

  for (const move of ["follows the session's rollout again", "follows another session"] as const) {
    test(`a subagent's page asked for before the host ${move} gives no answer after it`, async () => {
      const where = await recorded(nested())
      const session = host(where)
      const history = AgentStreamChildren.prototype.history
      const held = Promise.withResolvers<void>()
      let read = 0
      const delayed = spyOn(AgentStreamChildren.prototype, "history").mockImplementation(
        async function (this: AgentStreamChildren, sessionID: string, before: string) {
          const page = await history.call(this, sessionID, before)
          read += 1
          await held.promise
          return page
        },
      )
      try {
        await session.watch()
        const cursor = await session.cursor(CHILD)
        const reply = session.send(cursor)
        await until("the page is read", () => (read > 0 ? true : undefined))
        if (move === "follows another session") {
          session.rebind("codex-subagent-pages-next")
          await session.view()
        }
        await session.follow()
        held.resolve()
        await session.pages(await session.cursor(CHILD, cursor))
        await settle()
        expect(session.nats.repliesOn(reply)).toEqual([])
      } finally {
        delayed.mockRestore()
        await session.stop()
      }
    })
  }

  test("a subagent already running when a viewer first watches carries its cursor in the frames that answer the watch", async () => {
    const where = await recorded(new Map())
    const session = host(where)
    try {
      await session.follow()
      await writeFile(childFile(where, CHILD), body(lines(`${NESTED}/${CHILD}.jsonl`)))
      await until("the host has read the subagent's rollout", session.subagentRead)
      expect(session.frames()).toEqual([])
      await session.view()
      const first = session.frames().find((frame) => frame.kind === "subagents")
      expect(
        first?.kind === "subagents" &&
          first.subagents.map(({ id, transcriptCursor }) => [id, typeof transcriptCursor]),
      ).toEqual([[CHILD, "string"]])
    } finally {
      await session.stop()
    }
  })

  test("a subagent whose rollout is compressed or missing carries no cursor, and a rollout gone after its cursor answers an empty page", async () => {
    const where = await recorded(new Map())
    await writeFile(childFile(where, CHILD, ".jsonl.zst"), "not a rollout")
    const session = host(where)
    try {
      await session.watch()
      const frame = await until("the subagent row", () => {
        const listed = session.subagents()
        return listed?.kind === "subagents" && listed.subagents.length > 0 ? listed : undefined
      })
      expect(frame.subagents.map(({ id, transcriptCursor }) => [id, transcriptCursor])).toEqual([
        [CHILD, undefined],
      ])

      await writeFile(childFile(where, CHILD), body(lines(`${NESTED}/${CHILD}.jsonl`)))
      const cursor = await session.cursor(CHILD)
      await rm(childFile(where, CHILD))
      const pages = await session.pages(cursor)
      expect(pages.map((page) => rows(page.frames).length)).toEqual([0])
    } finally {
      await session.stop()
    }
  })

  test("pages of five subagents read at once each hold their whole rollout, also when the rollouts go before their rows are read", async () => {
    const directory = directories()
    const paths = ["a", "b", "c", "d", "e"].map((name) => join(directory, `${name}.jsonl`))
    for (const path of paths) await writeFile(path, body(lines(`${NESTED}/${CHILD}.jsonl`)))
    const bodies = async (
      source: AgentStreamHistorySource<unknown>,
      before: () => Promise<void> = async () => undefined,
    ) => {
      const read = await source.read()
      if (read === undefined) return undefined
      await before()
      return (
        await read.withMessageBodies((materialize) => Promise.all(read.messages.map(materialize)))
      )?.length
    }
    const alone = new CodexSubagentRollouts(
      () => undefined,
      () => SOURCES,
    )
    const rollouts = new CodexSubagentRollouts(
      () => undefined,
      () => SOURCES,
    )
    let waiting = 0
    const all = Promise.withResolvers<void>()
    const gone = Promise.withResolvers<void>()
    const before = async (): Promise<void> => {
      waiting += 1
      if (waiting === paths.length) all.resolve()
      await gone.promise
    }
    try {
      const whole = await bodies(alone.source(paths[0] ?? ""))
      expect(whole).toBeGreaterThan(0)
      const read = Promise.all(paths.map((path) => bodies(rollouts.source(path), before)))
      await all.promise
      for (const path of paths) await rm(path)
      gone.resolve()
      expect(await read).toEqual(paths.map(() => whole))
      expect(rollouts.kept()).toBe(4)
    } finally {
      alone.clear()
      rollouts.clear()
    }
  })

  test("at most four child records stay held, none past a minute after a read whose rows nobody reads, a dropped one reads again whole, and a missing one is not held", async () => {
    const directory = directories()
    const paths = ["a", "b", "c", "d", "e"].map((name) => join(directory, `${name}.jsonl`))
    for (const path of paths) await writeFile(path, body(lines(`${NESTED}/${CHILD}.jsonl`)))
    const rollouts = new CodexSubagentRollouts(
      () => undefined,
      () => SOURCES,
    )
    jest.useFakeTimers()
    try {
      const sources = paths.map((path) => rollouts.source(path))
      const whole = (await sources[0]?.read())?.messages.length
      expect(whole).toBeGreaterThan(0)
      for (const source of sources.slice(1)) await source.read()
      expect(rollouts.kept()).toBe(4)
      jest.advanceTimersByTime(59_000)
      expect(rollouts.kept()).toBe(4)
      jest.advanceTimersByTime(1_000)
      expect(rollouts.kept()).toBe(0)
      expect((await sources[0]?.read())?.messages.length).toBe(whole)
      expect(await rollouts.source(join(directory, "missing.jsonl")).read()).toBeUndefined()
      expect(rollouts.kept()).toBe(1)
    } finally {
      rollouts.clear()
      jest.useRealTimers()
    }
  })

  test("a child record stays open while its page is read, through the read of its rows, and closes a minute after that read ends", async () => {
    const directory = directories()
    const paths = ["a", "b", "c", "d", "e"].map((name) => join(directory, `${name}.jsonl`))
    for (const path of paths) await writeFile(path, body(lines(`${NESTED}/${CHILD}.jsonl`)))
    const rollouts = new CodexSubagentRollouts(
      () => undefined,
      () => SOURCES,
    )
    const [first, ...others] = paths.map((path) => rollouts.source(path))
    const paused = Promise.withResolvers<void>()
    const resumed = Promise.withResolvers<void>()
    const read = CodexRollout.prototype.read
    const pausing = spyOn(CodexRollout.prototype, "read").mockImplementationOnce(function (
      this: CodexRollout,
    ) {
      const rows = read.call(this)
      if (rows === undefined) return rows
      return {
        ...rows,
        withMessageBodies: async (use) => {
          paused.resolve()
          await resumed.promise
          return rows.withMessageBodies(use)
        },
      }
    })
    jest.useFakeTimers()
    try {
      const reading = first?.read()
      jest.advanceTimersByTime(60_000)
      const rows = await reading
      expect(rows?.messages.length).toBeGreaterThan(0)
      const bodies = rows?.withMessageBodies((materialize) =>
        Promise.all(rows.messages.map(materialize)),
      )
      await paused.promise
      for (const other of others) await other.read()
      await rm(paths[0] ?? "")
      jest.advanceTimersByTime(60_000)
      resumed.resolve()
      expect((await bodies)?.length).toBe(rows?.messages.length)
      expect(rollouts.kept()).toBe(1)
      jest.advanceTimersByTime(59_000)
      expect(rollouts.kept()).toBe(1)
      jest.advanceTimersByTime(1_000)
      expect(rollouts.kept()).toBe(0)
    } finally {
      resumed.resolve()
      pausing.mockRestore()
      rollouts.clear()
      jest.useRealTimers()
    }
  })

  test("a rollout replaced at its path pages the new rollout, and a rollout whose read refuses twice answers nothing", async () => {
    const directory = directories()
    const path = join(directory, "child.jsonl")
    const answering = (text: string): string =>
      body([
        JSON.stringify({
          ordinal: 0,
          payload: { cwd: "/example" },
          timestamp: "2026-12-29T20:00:00.000Z",
          type: "session_meta",
        }),
        JSON.stringify({
          ordinal: 1,
          payload: {
            content: [{ text, type: "output_text" }],
            id: "the-answer",
            role: "assistant",
            type: "message",
          },
          timestamp: "2026-12-29T20:00:01.000Z",
          type: "response_item",
        }),
      ])
    await writeFile(path, answering("FIRST ROLLOUT"))
    const rollouts = new CodexSubagentRollouts(
      () => undefined,
      () => SOURCES,
    )
    const children = new AgentStreamChildren()
    const cursor = children.cursor(path, rollouts.source(path))
    const texts = async (): Promise<string[] | undefined> => {
      const page = await children.history(SESSION, cursor)
      return page === undefined ? undefined : rows(page.frames).flatMap(said)
    }
    try {
      expect(await texts()).toEqual(["FIRST ROLLOUT"])
      await rm(path)
      await writeFile(path, answering("SECOND ROLLOUT"))
      expect(await texts()).toEqual(["SECOND ROLLOUT"])
      const refusing = spyOn(CodexRollout.prototype, "read").mockReturnValue(undefined)
      try {
        expect(await texts()).toBeUndefined()
        expect(refusing).toHaveBeenCalledTimes(2)
      } finally {
        refusing.mockRestore()
      }
    } finally {
      children.clear()
      rollouts.clear()
    }
  })
})

type ToolCallPart = Extract<AgentStreamPart, { type: "tool-call" }>

function toolCalls(frames: readonly RowFrame[]): Map<string, ToolCallPart> {
  const found = new Map<string, ToolCallPart>()
  for (const frame of frames) {
    if (frame.kind !== "message") continue
    for (const part of frame.message.parts) {
      if (part.type === "tool-call") found.set(part.toolCallId, part)
    }
  }
  return found
}

function said(frame: RowFrame): string[] {
  return frame.kind === "message"
    ? frame.message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []))
    : []
}

async function childPage(child: readonly string[]): Promise<RowFrame[]> {
  const session = host(await recorded(new Map([[CHILD, body(child)]])))
  try {
    await session.watch()
    return older(await session.pages(await session.cursor(CHILD)))
  } finally {
    await session.stop()
  }
}

function failedCall(frames: readonly RowFrame[]): boolean | undefined {
  const result = frames.find((frame) => keyOf(frame) === "t:call_exec_command_4")
  return result?.kind === "tool-result" ? result.result.isError : undefined
}

async function ownPage(text: string): Promise<RowFrame[]> {
  const where = await recorded(new Map())
  await writeFile(where.path, text)
  const session = host(where)
  try {
    await session.watch()
    const replay = await session.replay()
    const earlier = typeof replay.earlier === "string" ? await session.pages(replay.earlier) : []
    return [...older(earlier), ...rows(replay.frames)]
  } finally {
    await session.stop()
  }
}

describe("what a Codex subagent's page draws from its rollout", () => {
  test("a page draws the rows that the session's own page draws from the same rollout, and leaves out the same ones", async () => {
    const kinds = lines("rollout-kinds.jsonl")
    const own = await ownPage(body(kinds))
    expect(own.length).toBeGreaterThan(10)
    const page = await childPage(kinds)
    expect(page.map(keyOf)).toEqual(own.map(keyOf))
    expect(page.map(shown)).toEqual(own.map(shown))
  })

  test("a page keeps the first of two events that share one id, as the session's own page does", async () => {
    const compaction = (ordinal: number, message: string): string =>
      JSON.stringify({
        ordinal,
        payload: { id: "compacted-twice", message },
        timestamp: `2026-11-13T23:59:2${ordinal - 200}.000Z`,
        type: "compacted",
      })
    const twice = [
      ...lines("rollout-kinds.jsonl"),
      compaction(200, "FIRST COMPACTION"),
      compaction(201, "SECOND COMPACTION"),
    ]
    const own = await ownPage(body(twice))
    expect(own.flatMap(said)).toContain("FIRST COMPACTION")
    expect(own.flatMap(said)).not.toContain("SECOND COMPACTION")
    const page = await childPage(twice)
    expect(page.map(keyOf)).toEqual(own.map(keyOf))
    expect(page.map(shown)).toEqual(own.map(shown))
  })

  test("a page holds the subagent's own rows and none of the parent's history its rollout copies first", async () => {
    const child = lines(`${NESTED}/${CHILD}.jsonl`)
    const copied = await drawnAsSession(body(child))
    const ownRows = await drawnAsSession(body(own(child)))
    const copiedOnly = [...copied.keys()].filter((key) => !ownRows.has(key))
    expect(copiedOnly.length).toBeGreaterThan(0)

    const page = await childPage(child)
    expect(page.map(keyOf)).toEqual([...ownRows.keys()])
    expect(page.map(keyOf)).not.toContain(copiedOnly[0])
    expect(page.map(shown)).toEqual([...ownRows.values()])
    const words = page.flatMap(said)
    expect(words).not.toContain("Codex environment:")
    expect(words).toContain("CHILD-TASK: check the notes")
    expect(words).toContain("CHILD done.")
    expect(words.some((text) => text.includes("GRANDCHILD done."))).toBe(true)
    expect(words).not.toContain("GRANDCHILD-TASK: say hi")
  })

  test("the start of the subagent's own history comes from the rollout's first line only", async () => {
    const grandchild = lines(`${NESTED}/${GRANDCHILD}.jsonl`)
    const inherited = grandchild.findIndex((line) => line.includes("CHILD-TASK: check the notes"))
    const task = grandchild.findIndex((line) => line.includes('"UserMessage"'))
    const place = JSON.parse(grandchild[inherited] ?? "{}")
    const copy = JSON.parse(grandchild[task] ?? "{}")
    copy.ordinal = place.ordinal
    copy.timestamp = place.timestamp
    copy.payload.item.id = "copied-task"
    copy.payload.item.content[0].text = "COPIED-TASK: a parent's words"
    const composed = grandchild.toSpliced(inherited, 1, JSON.stringify(copy))
    expect(JSON.parse(composed[1] ?? "{}").payload.subagent_history_start_ordinal).toBeLessThan(
      place.ordinal,
    )
    const drawn = [...(await drawnAsSession(body(composed))).values()].flatMap((message) =>
      JSON.stringify(message),
    )
    expect(drawn.some((text) => text.includes("COPIED-TASK"))).toBe(true)

    const words = (await childPage(composed)).flatMap(said)
    expect(words).not.toContain("COPIED-TASK: a parent's words")
    expect(words).toContain("GRANDCHILD-TASK: say hi")
  })

  test("a rollout whose first line names no start of its own history draws every line, as the session's page does", async () => {
    const child = lines(`${NESTED}/${CHILD}.jsonl`)
    const header = JSON.parse(child[0] ?? "{}")
    delete header.payload.subagent_history_start_ordinal
    const unmarked = [JSON.stringify(header), ...child.slice(1)]
    const page = await childPage(unmarked)
    expect(page.map(keyOf)).toEqual([...(await drawnAsSession(body(unmarked))).keys()])
    expect(page.flatMap(said)).toContain("Codex environment:")
  })

  test("a subagent's failed call says failed when Codex records the failure before the call's output", async () => {
    const child = lines(`${NESTED}/${CHILD}.jsonl`)
    const failure = child.findIndex((line) => line.includes('"status":"failed"'))
    expect(child[failure + 1]).toContain('"function_call_output"')
    expect(failedCall(await childPage(child))).toBe(true)
  })

  test("a subagent's failed call says failed when Codex records the failure after the call's output", async () => {
    const child = lines(`${NESTED}/${CHILD}.jsonl`)
    const failure = child.findIndex((line) => line.includes('"status":"failed"'))
    const reordered = child.toSpliced(failure, 2, child[failure + 1] ?? "", child[failure] ?? "")
    expect(failedCall(await childPage(reordered))).toBe(true)
  })

  test("a subagent's command that runs on in the background reads its recorded end on the subagent's page, incomplete once the Codex process that ran it is gone, and running while it runs", async () => {
    const child = lines(`${NESTED}/${CHILD}.jsonl`)
    const finished = child.findLastIndex((line) => line.includes('"task_complete"'))
    const since = Date.parse("2026-12-29T19:57:55.400Z")
    const ended = since + 4_990
    const running =
      "Chunk ID: dcd743\nWall time: 0.3017 seconds\nProcess running with session ID 67591\nOriginal token count: 0\nOutput:\n"
    let ordinal = 2_000
    const line = (at: number, type: string, payload: object): string =>
      JSON.stringify({ ordinal: ordinal++, payload, timestamp: new Date(at).toISOString(), type })
    const started = (callId: string, at: number): string[] => [
      line(at, "response_item", {
        arguments: JSON.stringify({ cmd: "sleep 60" }),
        call_id: callId,
        name: "exec_command",
        type: "function_call",
      }),
      line(at + 1, "response_item", {
        call_id: callId,
        output: running,
        type: "function_call_output",
      }),
    ]
    const commands = ["ended_in_child", "gone_with_codex", "runs_in_child"]
    const page = await childPage(
      child.toSpliced(
        finished,
        0,
        ...started("ended_in_child", since),
        ...started("gone_with_codex", since + 10),
        line(ended + 1, "event_msg", {
          completed_at_ms: ended,
          item: {
            command: ["/bin/bash", "-lc", "sleep 60"],
            exit_code: 0,
            id: "ended_in_child",
            status: "completed",
            type: "CommandExecution",
          },
          started_at_ms: since,
          type: "item_completed",
        }),
        ...started("runs_in_child", NOW + 1_000),
      ),
    )
    const states = page.flatMap((frame) => {
      if (frame.kind !== "tool-result" || !commands.includes(frame.result.toolCallId)) return []
      const { endedAt, status, toolCallId } = frame.result
      return [status === "completed" ? [toolCallId, status, endedAt] : [toolCallId, status]]
    })
    expect(states).toEqual([
      ["ended_in_child", "completed", ended],
      ["gone_with_codex", "incomplete"],
      ["runs_in_child", "in_progress"],
    ])
  })

  test("a subagent's page describes its calls from its own rollout, with the start time that its live frame lacks", async () => {
    const child = lines(`${NESTED}/${CHILD}.jsonl`)
    const page = await childPage(child)
    const call = toolCalls(page).get("call_exec_command_4")
    expect(call).toMatchObject({
      kind: "execute",
      startedAt: 1_798_574_274_702,
      view: { command: "echo child ran; false", kind: "execute" },
    })
    expect(toolCalls(page).get("call_spawn_agent_5")).toMatchObject({
      kind: "subagent",
      view: { kind: "subagent", tasks: [{ title: "GRANDCHILD-TASK: say hi" }] },
    })
    const result = page.find((frame) => keyOf(frame) === "t:call_exec_command_4")
    expect(result?.kind === "tool-result" && result.result).toMatchObject({
      endedAt: 1_798_574_274_709,
      status: "failed",
      view: { exitCode: 1, kind: "execute" },
    })
    const live = toolCalls(await liveAsSession(body(own(child)))).get("call_exec_command_4")
    expect(live?.kind).toBe("execute")
    expect(live?.startedAt).toBeUndefined()
  })

  test("a subagent's page is described from its own rollout only, also when another followed subagent holds the same call ids and later calls fill its page", async () => {
    const directory = directories()
    const first = join(directory, "first.jsonl")
    const second = join(directory, "second.jsonl")
    const line = (type: string, payload: object, at: number): string =>
      JSON.stringify({ payload, timestamp: new Date(at).toISOString(), type })
    const run = (id: string, at: number, exitCode: number): string[] => [
      line(
        "response_item",
        {
          arguments: JSON.stringify({ cmd: `echo ${id}` }),
          call_id: id,
          id: `fc-${id}`,
          name: "exec_command",
          type: "function_call",
        },
        at,
      ),
      line(
        "event_msg",
        {
          completed_at_ms: at + 2,
          item: {
            exit_code: exitCode,
            id,
            status: exitCode === 0 ? "completed" : "failed",
            type: "CommandExecution",
          },
          started_at_ms: at + 1,
          type: "item_completed",
        },
        at + 3,
      ),
      line(
        "response_item",
        { call_id: id, output: "opaque", type: "function_call_output" },
        at + 4,
      ),
    ]
    const plan = (at: number): string[] => [
      line(
        "response_item",
        {
          arguments: JSON.stringify({ plan: [{ status: "pending", step: `PLAN AT ${at}` }] }),
          call_id: "plan_shared",
          id: "fc-plan",
          name: "update_plan",
          type: "function_call",
        },
        at,
      ),
      line(
        "response_item",
        { call_id: "plan_shared", output: "Plan updated", type: "function_call_output" },
        at + 4,
      ),
    ]
    const later = Array.from({ length: 201 }, (_, index) =>
      run(`later-${index}`, 200 + index * 10, 0),
    )
    await writeFile(first, body([...plan(90), ...run("shared", 100, 0), ...later.flat()]))
    await writeFile(second, body([...plan(5000), ...run("shared", 5000, 9)]))
    const rollouts = new CodexSubagentRollouts(
      () => undefined,
      () => SOURCES,
    )
    const children = new AgentStreamChildren({ describeTools: rollouts.describeTools })
    try {
      await rollouts.source(second).read()
      const frames: RowFrame[] = []
      let cursor: string | undefined = children.cursor(first, rollouts.source(first))
      for (let pages = 0; cursor !== undefined && pages < MAX_PAGES; pages += 1) {
        const page: AgentStreamHistoryPage | undefined = await children.history(SESSION, cursor)
        frames.push(...rows(page?.frames ?? []))
        cursor = page?.earlier
      }
      expect(toolCalls(frames).get("shared")).toMatchObject({ kind: "execute", startedAt: 101 })
      const result = frames.find((frame) => keyOf(frame) === "t:shared")
      expect(result?.kind === "tool-result" && result.result).toMatchObject({
        endedAt: 102,
        status: "completed",
        view: { exitCode: 0, kind: "execute" },
      })
      expect(toolCalls(frames).get("plan_shared")?.view).toEqual({
        kind: "plan",
        plan: { entries: [{ content: "PLAN AT 90", status: "pending" }] },
      })
    } finally {
      children.clear()
      rollouts.clear()
    }
  })

  test("a call Codex ran inside a code-mode script keeps one key live, in the replay, on earlier pages and on a subagent's page, with the same fields", async () => {
    const rollout = padded(lines("work-0.174.0-nested-calls.jsonl"), 260)
    const isNested = (key: string): boolean => key.includes("exec-")
    const live = [...new Set((await liveAsSession(body(rollout))).map(keyOf))]
    expect(live.filter(isNested)).toHaveLength(10)
    const where = await recorded(new Map())
    await writeFile(where.path, body(rollout))
    const session = host(where)
    let own: RowFrame[]
    try {
      await session.watch()
      const replay = await session.replay()
      expect(rows(replay.frames).map(keyOf).filter(isNested)).toEqual([])
      const earlier = older(await session.pages(String(replay.earlier)))
      own = [...earlier, ...rows(replay.frames)]
    } finally {
      await session.stop()
    }
    expect(own.map(keyOf)).toEqual(live)
    const page = await childPage(rollout)
    expect(page.map(keyOf)).toEqual(live)
    expect(page.map(shown)).toEqual(own.map(shown))
    const call = toolCalls(page).get("exec-1f27db29-ddfa-405a-a0c5-d425c9d29c96")
    expect(call).toMatchObject({ kind: "execute", startedAt: 1_798_586_932_751 })
  })
})

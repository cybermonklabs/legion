import { describe, expect, jest, test } from "bun:test"
import { readFileSync } from "node:fs"
import { appendFile, mkdir, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  type TranscriptSources,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { followCodexChild } from "../src/codex/codex-child-rollouts"
import { followRollout } from "../src/codex/codex-history"
import { CodexSubagentRollouts } from "../src/codex/codex-subagent-rollouts"
import type { TranscriptFollower } from "../src/codex/codex-transcript"
import { historyRequest, settle, watchRequest } from "./agent-stream-harness"
import { FakeNats } from "./channel-session-harness"

const SESSION = "codex-subagent-pages"
const NOW = Date.parse("2026-12-29T20:00:00.000Z")
const SOURCES: TranscriptSources = { kind: "sessions", sessions: ["parent-of-the-session"] }
const FIXTURES = join(import.meta.dir, "fixtures", "codex")
const NESTED = "work-0.174.0-nested"
const CHILD = "01a2c361-77c1-7000-8000-000000000008"
const GRANDCHILD = "01a2c361-7908-7000-8000-000000000012"
const MAX_PAGES = 10

const directories = temporaryDirectories("codex-subagent-pages-")

function lines(name: string): string[] {
  return readFileSync(join(FIXTURES, name), "utf8").trimEnd().split("\n")
}

function body(rows: readonly string[]): string {
  return `${rows.join("\n")}\n`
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
  return frame.kind === "message" ? frame.message : frame.result
}

function older(pages: readonly AgentStreamHistoryPage[]): RowFrame[] {
  return pages.toReversed().flatMap((page) => rows(page.frames))
}

function host(where: Where) {
  const nats = new FakeNats()
  const warnings: string[] = []
  const warn = (text: string): void => void warnings.push(text)
  const stream = startCodexAgentStream({
    connection: nats,
    followChild: (id, options) => followCodexChild(id, { ...options, pollMs: 20 }),
    now: () => NOW,
    sessionId: SESSION,
    transcriptSources: () => SOURCES,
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
  const ask = async (before: string): Promise<AgentStreamHistoryPage> => {
    asked += 1
    const reply = `_INBOX.${asked}`
    nats.emit(agentStreamControlSubject(session), JSON.stringify(historyRequest(before)), reply)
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
  return {
    nats,
    warnings,
    frames,
    subagents,
    async watch(): Promise<void> {
      nats.emit(agentStreamControlSubject(session), JSON.stringify(watchRequest))
      await until("a viewer watches", () => frames().some((frame) => frame.kind === "settings"))
      const following = followRollout({ ...where, pollMs: 20, stream, warn })
      follower = following
      await following.read()
    },
    async cursor(id: string): Promise<string> {
      return until(`a cursor for ${id}`, () => {
        const frame = subagents()
        if (frame?.kind !== "subagents") return undefined
        return frame.subagents.find((subagent) => subagent.id === id)?.transcriptCursor
      })
    },
    pages,
    rebind(next: string): void {
      follower?.stop()
      stream.rebind(next)
      session = next
    },
    async silent(before: string, answered: string): Promise<string[]> {
      asked += 1
      const reply = `_INBOX.${asked}`
      nats.emit(agentStreamControlSubject(session), JSON.stringify(historyRequest(before)), reply)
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

async function drawnAsSession(text: string): Promise<Map<string, unknown>> {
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
    return new Map(rows(session.frames()).map((frame) => [keyOf(frame), shown(frame)] as const))
  } finally {
    await session.stop()
  }
}

describe("a Codex subagent's own pages", () => {
  test("a listed subagent whose rollout the host finds carries a cursor, and its pages hold the rows the session's own page draws from that rollout, newest page first, while it runs, after it ends and from a restarted host", async () => {
    const child = padded(lines(`${NESTED}/${CHILD}.jsonl`), 260)
    const cut = child.findIndex((line) => line.includes("msg_child_note_130"))
    const partial = child[cut] ?? ""
    const where = await recorded(
      new Map([[CHILD, `${body(child.slice(0, cut))}${partial.slice(0, 40)}`]]),
    )
    const running = await drawnAsSession(body(child.slice(0, cut)))
    const ended = await drawnAsSession(body(child))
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
        expect(page.transcriptSources).toEqual(SOURCES)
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

  test("at most four child records stay held, none past a minute of no reads, and a dropped one reads again whole", async () => {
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
    } finally {
      rollouts.clear()
      jest.useRealTimers()
    }
  })
})

import { expect, spyOn, test } from "bun:test"
import * as fs from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  agentStreamControlSubject,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModEvent } from "../hooks/mod-protocol"
import { TRANSCRIPT_READ_FAILED } from "../src/claude-transcript"
import { controlSubscription } from "../src/control-subscription"
import {
  CLEARED,
  conversationFrames,
  historyRequest,
  prompt,
  replayRequest,
  running,
  SESSION,
  settle,
  watchRequest,
} from "./agent-stream-harness"
import { FakeNats, waitFor } from "./channel-session-harness"

const { appendFile, mkdir, readFile, rename, writeFile } = fs
const temp = temporaryDirectories("claude-live-history-")

test("a restart replays a bounded native tail and new turns do not duplicate a mounted view", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const native = join(project, `${SESSION}.jsonl`)
  const index = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  await mkdir(project, { recursive: true })
  const userRow = (uuid: string, parentUuid: string | null, offset: number, text: string) => ({
    isSidechain: false,
    message: { content: [{ text, type: "text" }], role: "user" },
    parentUuid,
    sessionId: SESSION,
    timestamp: new Date(at + offset).toISOString(),
    type: "user",
    uuid,
  })
  const knownHistory = AGENT_STREAM_LIMITS.historyMessages + 9
  await writeFile(
    native,
    `${Array.from({ length: knownHistory }, (_, index) =>
      JSON.stringify(
        userRow(`old-${index}`, index === 0 ? null : `old-${index - 1}`, index, `prior ${index}`),
      ),
    ).join("\n")}\n`,
  )
  let now = at + 10_000
  const options = {
    now: () => now,
    tagFor: (uuid: string) => (uuid === "live-user-1" ? "dispatch-send" : undefined),
    transcript: { configDir, sessionId: SESSION },
  }
  const storedBeforeRestart = new Map<string, Extract<AgentStreamFrame, { kind: "message" }>>()
  const apply = (frames: readonly AgentStreamFrame[]): void => {
    for (const frame of conversationFrames(frames)) {
      const prior = storedBeforeRestart.get(frame.message.id)
      if (prior === undefined || frame.seq > prior.seq) {
        storedBeforeRestart.set(frame.message.id, frame)
      }
    }
  }
  const live = running(undefined, SESSION, options)
  let oldCursor: string
  const liveIds: string[] = []
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.initial")
    await waitFor(async () => live.answered("_INBOX.initial") !== undefined, "initial replay")
    const initial = live.answered("_INBOX.initial")
    if (typeof initial?.earlier !== "string") throw new Error("Expected the initial cursor")
    oldCursor = initial.earlier
    apply(initial.frames)

    let parent = `old-${knownHistory - 1}`
    for (const i of [1, 2]) {
      const user = `live-user-${i}`
      const turnId = `live-turn-${i}`
      const body = `live-answer-${i}`
      const step = { index: 0, kind: "step", model: "claude-sonnet-5", turnId } as const
      // The mod stamps each row and step with its own clock, as the rows below are stamped: the
      // prompt waits for the place the follower gives its row, and the step goes out at its
      // first snapshot's time, which its first response row then takes.
      live.mod.push(
        { ...prompt(user, "same question"), at: now + 49 },
        { kind: "turn-start", turnId },
        { ...step, at: now + 50, done: false, parts: [{ text: "", type: "reasoning" }] },
        {
          door: "response",
          kind: "append",
          message: {
            content: [{ thinking: "", type: "thinking" }],
            role: "assistant",
            type: "assistant",
          },
          origin: { kind: "model" },
          uuid: `${body}-thinking`,
        },
        {
          door: "response",
          kind: "append",
          message: {
            content: [{ text: "same answer", type: "text" }],
            role: "assistant",
            type: "assistant",
          },
          origin: { kind: "model" },
          uuid: `${body}-text`,
        },
        {
          ...step,
          at: now + 50,
          done: true,
          parts: [
            { text: "", type: "reasoning" },
            { text: "same answer", type: "text" },
          ],
        },
        { kind: "turn-complete", stopReason: "answer", turnId },
      )
      const answer = (
        kind: string,
        parentUuid: string,
        apiBlockIndex: number,
        content: object,
      ) => ({
        apiBlockIndex,
        isSidechain: false,
        message: { content: [content], id: `msg_${i}`, model: step.model, role: "assistant" },
        parentUuid,
        requestId: `req_${i}`,
        sessionId: SESSION,
        timestamp: new Date(now + 50 + apiBlockIndex).toISOString(),
        type: "assistant",
        uuid: `${body}-${kind}`,
      })
      const rows = [
        userRow(user, parent, now - at + 49, "same question"),
        answer("thinking", user, 0, { thinking: "", type: "thinking" }),
        answer("text", `${body}-thinking`, 1, { text: "same answer", type: "text" }),
      ]
      await appendFile(native, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
      parent = `${body}-text`
      // The prompt goes out once the follower places its row, and the step's snapshots once the
      // follower's read through the journal head ends (`readThrough`), which can be a read later:
      // the turn is out when both are.
      await until("the follower to place the prompt's row and to release the step", () => {
        const messages = conversationFrames(live.frames(SESSION)).map(({ message }) => message)
        return (
          messages.some(({ id }) => id === `u:${user}`) &&
          messages.some(({ id, streaming }) => id === `a:${turnId}:0` && streaming !== true)
        )
      })
      now += 200
      liveIds.push(`u:${user}`, `a:${turnId}:0`)
    }
    const streamed = live.frames(SESSION)
    expect(conversationFrames(streamed).some(({ message }) => message.streaming)).toBe(true)
    apply(streamed)
    expect(liveIds.every((id) => storedBeforeRestart.has(id))).toBe(true)
    // Each of the six rows' identities keeps the place the follower gave it.
    await waitFor(async () => {
      const content = await readFile(index, "utf8").catch(() => "")
      if (!content.endsWith("\n")) return false
      const placed = new Set<unknown>()
      for (const line of content.trim().split("\n")) {
        const identity = JSON.parse(line) as { readonly place?: unknown; readonly uuid?: unknown }
        if (typeof identity.place === "number") placed.add(identity.uuid)
      }
      return placed.size === 6
    }, "the six rows' places to reach disk")
    const annotations = await readFile(index, "utf8")
    expect(annotations).not.toContain("same question")
    expect(annotations).not.toContain("same answer")
    expect(annotations).not.toContain("req_")
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  now += 1_000
  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    await restarted.control(SESSION, replayRequest, "_INBOX.restarted")
    await waitFor(
      async () => restarted.answered("_INBOX.restarted") !== undefined,
      "restarted replay",
    )
    const replay = restarted.answered("_INBOX.restarted")
    if (typeof replay?.earlier !== "string") throw new Error("Expected the restarted cursor")
    const tail = conversationFrames(replay.frames)
    expect(tail).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
    expect(new TextEncoder().encode(JSON.stringify(replay.frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes,
    )
    const restored = tail.slice(-4)
    expect(restored.map(({ message }) => message.id)).toEqual(liveIds)
    for (const frame of restored) {
      const prior = storedBeforeRestart.get(frame.message.id)
      if (prior === undefined) throw new Error(`Expected a live frame for ${frame.message.id}`)
      expect(frame.message).toEqual(prior.message)
    }
    const mountedSize = storedBeforeRestart.size
    apply(replay.frames)
    expect(storedBeforeRestart.size).toBe(mountedSize)

    const pageReply = "_INBOX.first-page"
    await restarted.control(SESSION, historyRequest(replay.earlier), pageReply)
    await waitFor(async () => restarted.answered(pageReply) !== undefined, "the earlier page")
    const page = restarted.answered(pageReply)
    if (page === undefined) throw new Error("Expected an earlier page")
    expect(page).toMatchObject({ kind: "history" })
    expect(page.earlier).toBeUndefined()
    const all = [...conversationFrames(page.frames), ...tail].map(({ message }) => message.id)
    expect(all).toEqual([
      ...Array.from({ length: knownHistory }, (_, index) => `u:old-${index}`),
      ...liveIds,
    ])

    restarted.mod.push(prompt("post-restart", "same question"), {
      done: true,
      index: 0,
      kind: "step",
      model: "claude-sonnet-5",
      parts: [{ text: "same answer", type: "text" }],
      turnId: "post-restart",
    })
    await settle()
    apply(restarted.frames(SESSION))
    expect(storedBeforeRestart.size).toBe(mountedSize + 2)
    expect(storedBeforeRestart.get("u:post-restart")?.message.parts).toEqual([
      { text: "same question", type: "text" },
    ])
    expect(storedBeforeRestart.get("a:post-restart:0")?.message.parts).toEqual([
      { text: "same answer", type: "text" },
    ])
    await waitFor(
      async () => (await readFile(index, "utf8")).includes('"uuid":"post-restart"'),
      "the new prompt's identity annotation to reach disk",
    )

    await restarted.control(SESSION, historyRequest(oldCursor), "_INBOX.old-process")
    await restarted.control(SESSION, historyRequest(`${replay.earlier}x`), "_INBOX.corrupt")
    await restarted.control(SESSION, historyRequest(replay.earlier), "_INBOX.after-invalid")
    await waitFor(
      async () => restarted.answered("_INBOX.after-invalid") !== undefined,
      "the valid page after the old and corrupt cursor requests",
    )
    expect(restarted.answered("_INBOX.old-process")).toBeUndefined()
    expect(restarted.answered("_INBOX.corrupt")).toBeUndefined()
    restarted.runner.sessionAdopted(SESSION, CLEARED)
    await restarted.control(CLEARED, watchRequest)
    await restarted.control(CLEARED, historyRequest(replay.earlier), "_INBOX.old-session")
    await restarted.control(CLEARED, historyRequest(AGENT_STREAM_HISTORY_PROBE), "_INBOX.new-probe")
    await waitFor(
      async () => restarted.answered("_INBOX.new-probe") !== undefined,
      "the new session's probe after the old cursor request",
    )
    expect(restarted.answered("_INBOX.old-session")).toBeUndefined()
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

function nativeRow(uuid: string, parentUuid: string | null, at: number, body: object) {
  return {
    isSidechain: false,
    parentUuid,
    sessionId: SESSION,
    timestamp: new Date(at).toISOString(),
    uuid,
    ...body,
  }
}

function userText(uuid: string, parentUuid: string | null, at: number, text: string) {
  return nativeRow(uuid, parentUuid, at, {
    message: { content: [{ text, type: "text" }], role: "user" },
    type: "user",
  })
}

function answerRow(
  uuid: string,
  parentUuid: string,
  at: number,
  index: number,
  text: string,
  id?: string,
) {
  return nativeRow(uuid, parentUuid, at, {
    apiBlockIndex: index,
    message: {
      content: [{ text, type: "text" }],
      id,
      model: "claude-sonnet-5",
      role: "assistant",
      type: "message",
    },
    type: "assistant",
  })
}

function assistantFrames(frames: readonly AgentStreamFrame[]) {
  return conversationFrames(frames).filter(({ message }) => message.role === "assistant")
}

// The live view streams an answer from the mod's `turn.step` events, and ties each of the step's
// transcript rows to it by the row's own uuid, which `session.append` reports on the response
// door. That tie holds for a row that names no `message.id`, so the row read back from the
// transcript is the step's message, as it is for a row that names one.
test.each([
  ["one row without message.id", [["the streamed id-less answer", undefined]]],
  [
    "two rows without message.id",
    [
      ["the first id-less block of one step", undefined],
      ["the second id-less block of one step", undefined],
    ],
  ],
  [
    "a row with message.id, then a row without one",
    [
      ["the block with message.id", "msg_mixed"],
      ["the block without message.id", undefined],
    ],
  ],
  [
    "a row without message.id, then a row with one",
    [
      ["the block without message.id", undefined],
      ["the block with message.id", "msg_mixed"],
    ],
  ],
] as const)(
  "an answer streamed in one step as %s and read back from the transcript shows once in that step's message",
  async (_, blocks) => {
    const texts = blocks.map(([text]) => text)
    const configDir = temp()
    const project = join(configDir, "projects", "-workspace")
    const native = join(project, `${SESSION}.jsonl`)
    const index = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
    const at = Date.parse("2026-01-01T00:00:00.000Z")
    await mkdir(project, { recursive: true })
    await writeFile(native, `${JSON.stringify(userText("prior", null, at, "an earlier prompt"))}\n`)
    let now = at + 1_000
    const options = { now: () => now, transcript: { configDir, sessionId: SESSION } }
    const turnId = "idless-turn"
    // The step carries the mod's clock, as the pinned mod sends it: a step with none stands at the
    // receiver's clock, which no read of the transcript gives (`ClaudePlacement`).
    const step = { at: now + 1, index: 0, kind: "step", model: "claude-sonnet-5", turnId } as const
    const parts = texts.map((text) => ({ text, type: "text" as const }))
    const responses = parts.map(
      (part, block): ModEvent => ({
        door: "response",
        kind: "append",
        message: { content: [part], role: "assistant", type: "assistant" },
        origin: { kind: "model" },
        uuid: `answer-${block}`,
      }),
    )
    const live = running(undefined, SESSION, options)
    let streamed: Extract<AgentStreamFrame, { kind: "message" }> | undefined
    try {
      await live.control(SESSION, watchRequest)
      await live.control(SESSION, replayRequest, "_INBOX.initial")
      await waitFor(async () => live.answered("_INBOX.initial") !== undefined, "initial replay")
      live.mod.push(
        prompt("question", "the question"),
        { kind: "turn-start", turnId },
        { ...step, done: false, parts: parts.slice(0, 1) },
        ...responses,
        { ...step, done: true, parts },
        { kind: "turn-complete", stopReason: "answer", turnId },
      )
      const rows = [
        userText("question", "prior", now, "the question"),
        ...blocks.map(([text, id], block) =>
          answerRow(
            `answer-${block}`,
            block === 0 ? "question" : `answer-${block - 1}`,
            now + 50 + block,
            block,
            text,
            id,
          ),
        ),
      ]
      await appendFile(native, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
      // A step on the mod's clock goes out once the follower has read through the journal head
      // (`readThrough`), and its first row's place then moves it. That row's identity keeps the
      // place (`ClaudeRowIdentity`'s `place`), at which a restart draws the step.
      await waitFor(async () => {
        const content = await readFile(index, "utf8").catch(() => "")
        return (
          rows.every(({ uuid }) => content.includes(`"uuid":"${uuid}"`)) &&
          /"uuid":"answer-0".*"place"/.test(content)
        )
      }, "the identity annotations of the prompt and the answer's rows to reach disk")
      await settle()
      streamed = assistantFrames(live.frames(SESSION)).at(-1)
      expect(streamed?.message).toMatchObject({ id: `a:${turnId}:0`, parts })
    } finally {
      live.runner.stop()
      live.mod.close()
    }

    now += 1_000
    const restarted = running(undefined, SESSION, options)
    try {
      await restarted.control(SESSION, watchRequest)
      await restarted.control(SESSION, replayRequest, "_INBOX.restarted")
      await waitFor(
        async () => restarted.answered("_INBOX.restarted") !== undefined,
        "restarted replay",
      )
      const replay = conversationFrames(restarted.answered("_INBOX.restarted")?.frames ?? [])
      expect(replay.map(({ message }) => message.id)).toEqual([
        "u:prior",
        "u:question",
        `a:${turnId}:0`,
      ])
      expect(replay.at(-1)?.message).toEqual(streamed?.message)
    } finally {
      restarted.runner.stop()
      restarted.mod.close()
    }
  },
)

// Dispatch reads a Claude Code session's conversation only through these two control requests,
// whose bodies `Replay` and `History` in packages/envoy/internal/dispatch/agentstream/agentstream.go
// send; it reads no transcript file of its own.
test("Dispatch's replay and history requests return answers without message.id from the transcript", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  await mkdir(project, { recursive: true })
  const filler = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
    userText(`filler-${index}`, index === 0 ? "old-answer" : `filler-${index - 1}`, at + 10, "x"),
  )
  const rows = [
    userText("old-question", null, at, "an old question"),
    answerRow("old-answer", "old-question", at + 1, 0, "an old id-less answer"),
    ...filler,
    userText("new-question", filler.at(-1)?.uuid ?? null, at + 20, "a new question"),
    answerRow("new-answer", "new-question", at + 21, 0, "a new id-less answer"),
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const answers = (frames: readonly AgentStreamFrame[]) =>
    assistantFrames(frames).map(({ message }) => ({ id: message.id, parts: message.parts }))
  const restarted = running(undefined, SESSION, {
    now: () => at + 10_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await restarted.control(SESSION, watchRequest)
    await restarted.control(SESSION, replayRequest, "_INBOX.replay")
    await waitFor(async () => restarted.answered("_INBOX.replay") !== undefined, "the replay")
    const replay = restarted.answered("_INBOX.replay")
    expect(answers(replay?.frames ?? [])).toEqual([
      { id: "a:native-row:new-answer", parts: [{ text: "a new id-less answer", type: "text" }] },
    ])
    if (typeof replay?.earlier !== "string") throw new Error("Expected a cursor to earlier turns")

    await restarted.control(SESSION, historyRequest(replay.earlier), "_INBOX.page")
    await waitFor(async () => restarted.answered("_INBOX.page") !== undefined, "the earlier page")
    expect(answers(restarted.answered("_INBOX.page")?.frames ?? [])).toEqual([
      { id: "a:native-row:old-answer", parts: [{ text: "an old id-less answer", type: "text" }] },
    ])

    await restarted.control(SESSION, replayRequest, "_INBOX.reload")
    await waitFor(async () => restarted.answered("_INBOX.reload") !== undefined, "the reload")
    expect(answers(restarted.answered("_INBOX.reload")?.frames ?? [])).toEqual(
      answers(replay.frames),
    )
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

// After a lost write, the Legion bridge writes the lost turn back at the next start, before Claude
// Code starts, labelled as Legion's, with its own times, at the file's end; a gap row on the
// repaired answer where the later Send names a parent no source keeps; and a last-prompt row
// naming the later Send. The live view of that start draws the conversation Claude Code resumes,
// in its order, and nothing for the gap row, whose label alone marks it, and the follower places
// the next row after the later Send, as it would with no repair.
test("a start after the Legion bridge's repair draws the resumed conversation in its order and nothing for its gap row, and places its next row after the later Send", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const native = join(project, `${SESSION}.jsonl`)
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  const laterAt = at + 35_100
  const lost = (row: string) => ({ legion: { parent: "observed", repair: "lost_row", row } })
  const leaf = { lastPrompt: "the later Send", leafUuid: "later-send", sessionId: SESSION }
  const rows = [
    userText("question", null, at, "the question"),
    answerRow("answer", "question", at + 100, 0, "the answer", "msg_1"),
    userText("later-send", "closing-row", laterAt, "the later Send"),
    { ...leaf, type: "last-prompt" },
    { ...userText("lost-send", "answer", at + 5_000, "the lost Send"), ...lost("echo") },
    {
      ...answerRow("repaired-answer", "lost-send", at + 5_100, 0, "the repaired answer", "msg_2"),
      ...lost("assistant"),
    },
    nativeRow("gap", "repaired-answer", laterAt - 1, {
      attachment: { type: "date" },
      legion: { missing: "closing-row", repair: "gap_row" },
      rendered: [{ content: "A row Claude Code never printed is missing here." }],
      renderedRole: "system",
      type: "attachment",
    }),
    { ...leaf, legion: { repair: "leaf" }, type: "last-prompt" },
  ]
  await mkdir(project, { recursive: true })
  await writeFile(native, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  const placed = (frames: readonly AgentStreamFrame[]) =>
    conversationFrames(frames).map(({ message }) => ({ at: message.at, id: message.id }))
  const live = running(undefined, SESSION, {
    now: () => laterAt,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.restored")
    await waitFor(
      async () => live.answered("_INBOX.restored") !== undefined,
      "the replay of the repaired transcript",
    )
    expect(placed(live.answered("_INBOX.restored")?.frames ?? [])).toEqual([
      { at, id: "u:question" },
      { at: at + 100, id: "a:native:msg_1" },
      { at: at + 5_000, id: "u:lost-send" },
      { at: at + 5_100, id: "a:native:msg_2" },
      { at: laterAt, id: "u:later-send" },
    ])
    live.mod.push({ ...prompt("next", "the next prompt"), at: laterAt })
    await settle()
    await appendFile(
      native,
      `${JSON.stringify(userText("next", "later-send", laterAt, "the next prompt"))}\n`,
    )
    await waitFor(
      async () =>
        conversationFrames(live.frames(SESSION)).some(({ message }) => message.id === "u:next"),
      "the follower to place the next prompt's row",
    )
    expect(placed(live.frames(SESSION))).toEqual([{ at: laterAt + 1, id: "u:next" }])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a failed native restore replays the live ring and a later watch retries it", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const project = join(projects, "-workspace")
  // ENOTDIR is a failed read, not the ENOENT of a fresh session.
  await writeFile(projects, "")
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  const live = running(undefined, SESSION, {
    now: () => at + 1_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    live.mod.push(prompt("current", "a prompt during the outage"))
    await settle()
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.failed-restore")
    await waitFor(
      async () => live.answered("_INBOX.failed-restore") !== undefined,
      "the ring replay after a failed native restore",
    )
    expect(live.warnings.some((warning) => warning.includes("session's transcript"))).toBe(true)
    const fallback = live.answered("_INBOX.failed-restore")
    expect(typeof fallback?.earlier).toBe("string")
    expect(conversationFrames(fallback?.frames ?? []).map(({ message }) => message.id)).toEqual([
      "u:current",
    ])
    await live.control(SESSION, historyRequest(AGENT_STREAM_HISTORY_PROBE), "_INBOX.working")
    await waitFor(
      async () => live.answered("_INBOX.working") !== undefined,
      "the probe behind the failed replay",
    )
    expect(live.answered("_INBOX.failed-restore")).toEqual(fallback)

    await rename(projects, join(configDir, "blocked-projects"))
    await mkdir(project, { recursive: true })
    const row = {
      message: { content: [{ text: "a prompt before this process", type: "text" }], role: "user" },
      parentUuid: null,
      sessionId: SESSION,
      timestamp: new Date(at).toISOString(),
      type: "user",
      uuid: "prior",
    }
    await writeFile(join(project, `${SESSION}.jsonl`), `${JSON.stringify(row)}\n`)
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.recovered")
    await waitFor(
      async () => live.answered("_INBOX.recovered") !== undefined,
      "the replay after the transcript can be read",
    )
    expect(
      conversationFrames(live.answered("_INBOX.recovered")?.frames ?? []).map(
        ({ message }) => message.id,
      ),
    ).toEqual(["u:prior", "u:current"])
    expect(live.answered("_INBOX.failed-restore")).toEqual(fallback)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a failed native restore cursor pages earlier turns without another replay or watch", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const staged = join(configDir, "staged-projects")
  const project = join(staged, "-workspace")
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  const priorText = "a prompt before this process"
  const liveText = "a prompt during the outage"
  const rows = [
    { parentUuid: null, text: priorText, timestamp: at, uuid: "prior" },
    { parentUuid: "prior", text: liveText, timestamp: at + 1_001, uuid: "current" },
  ].map(({ parentUuid, text, timestamp, uuid }) =>
    JSON.stringify({
      message: { content: [{ text, type: "text" }], role: "user" },
      parentUuid,
      sessionId: SESSION,
      timestamp: new Date(timestamp).toISOString(),
      type: "user",
      uuid,
    }),
  )
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), `${rows.join("\n")}\n`)
  await writeFile(projects, "")
  const live = running(undefined, SESSION, {
    now: () => at + 1_000,
    transcript: { configDir, sessionId: SESSION },
  })
  const readFailures = () =>
    live.warnings.filter((warning) => warning.startsWith(TRANSCRIPT_READ_FAILED)).length
  try {
    live.mod.push(prompt("current", liveText))
    await settle()
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.fallback")
    await waitFor(async () => live.answered("_INBOX.fallback") !== undefined, "the fallback replay")
    const fallback = live.answered("_INBOX.fallback")
    if (typeof fallback?.earlier !== "string") throw new Error("Expected a fallback cursor")
    expect(conversationFrames(fallback.frames).map(({ message }) => message.id)).toEqual([
      "u:current",
    ])
    const failuresBeforePage = readFailures()
    expect(failuresBeforePage).toBeGreaterThan(0)

    const request = historyRequest(fallback.earlier)
    const blockedReply = "_INBOX.blocked-page"
    await live.control(SESSION, request, blockedReply)
    await waitFor(
      async () => readFailures() > failuresBeforePage || live.answered(blockedReply) !== undefined,
      "the first page attempt while the transcript is unreadable",
    )
    await settle()
    expect(readFailures()).toBeGreaterThan(failuresBeforePage)
    expect(live.answered(blockedReply)).toBeUndefined()

    await rename(projects, join(configDir, "blocked-projects"))
    await rename(staged, projects)
    const pageReply = "_INBOX.recovered-page"
    await live.control(SESSION, request, pageReply)
    await waitFor(async () => live.answered(pageReply) !== undefined, "the recovered earlier page")
    const page = live.answered(pageReply)
    expect(page).toMatchObject({ kind: "history" })
    expect(page?.earlier).toBeUndefined()
    expect(conversationFrames(page?.frames ?? []).map(({ message }) => message.id)).toEqual([
      "u:prior",
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a replay waiting on an old native restore cannot answer after a clear on a fixed route", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const previousPath = join(project, `${SESSION}.jsonl`)
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  await mkdir(project, { recursive: true })
  await writeFile(previousPath, "")
  const row = {
    message: { content: [{ text: "the new native session", type: "text" }], role: "user" },
    parentUuid: null,
    sessionId: CLEARED,
    timestamp: new Date(at).toISOString(),
    type: "user",
    uuid: "new",
  }
  await writeFile(join(project, `${CLEARED}.jsonl`), `${JSON.stringify(row)}\n`)

  const openingOld = Promise.withResolvers<void>()
  const releaseOld = Promise.withResolvers<void>()
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    if (args[0] === previousPath) {
      openingOld.resolve()
      await releaseOld.promise
      throw new Error("the old transcript could not be opened")
    }
    return realOpen(...args)
  })
  const route = "fixed-envoy-route"
  const live = running(undefined, route, {
    followsSessionId: false,
    now: () => at + 1_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(route, watchRequest)
    await openingOld.promise
    await live.control(route, replayRequest, "_INBOX.stale")
    live.mod.moveSession(CLEARED)
    await live.control(route, replayRequest, "_INBOX.new")
    await waitFor(async () => live.answered("_INBOX.new") !== undefined, "the new native replay")
    expect(
      conversationFrames(live.answered("_INBOX.new")?.frames ?? []).map(
        ({ message }) => message.id,
      ),
    ).toEqual(["u:new"])

    releaseOld.resolve()
    await waitFor(
      async () => live.warnings.some((warning) => warning.includes("the old transcript")),
      "the old native read to finish",
    )
    await settle()
    expect(live.answered("_INBOX.stale")).toBeUndefined()
  } finally {
    releaseOld.resolve()
    opens.mockRestore()
    live.runner.stop()
    live.mod.close()
  }
})

test("a fresh Claude session with no transcript answers a watch, probe and replay", async () => {
  const live = running(undefined, SESSION, {
    transcript: { configDir: temp(), sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, historyRequest(AGENT_STREAM_HISTORY_PROBE), "_INBOX.probe")
    expect(live.answered("_INBOX.probe")).toEqual({
      frames: [],
      kind: "history",
      session_id: SESSION,
      v: AGENT_STREAM_PROTOCOL,
    })
    await live.control(SESSION, replayRequest, "_INBOX.empty")
    await waitFor(async () => live.answered("_INBOX.empty") !== undefined, "the fresh replay")
    expect(conversationFrames(live.answered("_INBOX.empty")?.frames ?? [])).toEqual([])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test.each(["clear", "handoff"])(
  "a pending page does not hold watch/replay or publish after %s",
  async (move) => {
    const original = new FakeNats()
    const next = new FakeNats()
    const reading = Promise.withResolvers<void>()
    const result = Promise.withResolvers<string>()
    let session = SESSION
    let watched = 0
    const control = controlSubscription({
      answer: (request) => {
        if (request.type === "watch") {
          watched += 1
          return undefined
        }
        return "replay"
      },
      connection: original,
      history: () => {
        reading.resolve()
        return result.promise
      },
      session: () => session,
      warn: (warning) => {
        throw new Error(warning)
      },
    })
    control.start()
    try {
      const subject = agentStreamControlSubject(SESSION)
      original.emit(subject, JSON.stringify(historyRequest("a-cursor")), "_INBOX.old")
      await reading.promise
      original.emit(subject, JSON.stringify(watchRequest))
      original.emit(subject, JSON.stringify(replayRequest), "_INBOX.quick")
      await settle()
      expect(watched).toBe(1)
      expect(original.published.map(({ subject }) => subject)).toEqual(["_INBOX.quick"])

      if (move === "clear") {
        session = CLEARED
        control.moved()
      } else {
        control.useConnection(next)
      }
      result.resolve("stale")
      await settle()
      expect(original.published.map(({ subject }) => subject)).toEqual(["_INBOX.quick"])
      expect(next.published).toEqual([])
    } finally {
      control.stop()
    }
  },
)

test("a prompt recorded after restored turns that sort after its stamp keeps the position live gave it in a page and in a restore", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const staged = join(configDir, "staged-projects")
  const project = join(projects, "-workspace")
  const native = join(project, `${SESSION}.jsonl`)
  const index = join(projects, `.${SESSION}.envoy-stream.jsonl`)
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  const row = (uuid: string, parentUuid: string | null, offset: number, content: object[]) =>
    `${JSON.stringify({
      isSidechain: false,
      message: { content, role: "user" },
      parentUuid,
      sessionId: SESSION,
      timestamp: new Date(at + offset).toISOString(),
      type: "user",
      uuid,
    })}\n`
  const lateText = "a prompt stamped before the turns this process restored"
  await mkdir(project, { recursive: true })
  // More than a replay holds, in parts small enough that a page's copy cut to its budget leaves
  // no room for another row: each read's cut falls beside it.
  const large = Array.from({ length: 12_000 }, () => ({ text: "x".repeat(40), type: "text" }))
  await writeFile(
    native,
    `${row("older", null, 0, [{ text: "the request", type: "text" }])}${row("newer", "older", 4_000, large)}`,
  )
  const placed = (frames: readonly AgentStreamFrame[]) =>
    conversationFrames(frames).map(({ message }) => ({ at: message.at, id: message.id }))
  let now = at + 5_000
  const options = { now: () => now, transcript: { configDir, sessionId: SESSION } }
  const live = running(undefined, SESSION, options)
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.restored-before")
    await waitFor(
      async () => live.answered("_INBOX.restored-before") !== undefined,
      "the replay of the restored turns",
    )
    // The host's clock stepped back: the next prompt is stamped before the turns just restored.
    now = at + 2_000
    live.mod.push(prompt("late", lateText))
    await settle()
    await appendFile(native, row("late", "newer", 2_010, [{ text: lateText, type: "text" }]))
    expect(placed(live.frames(SESSION))).toEqual([{ at: at + 4_001, id: "u:late" }])
    await waitFor(
      async () => (await readFile(index, "utf8").catch(() => "")).includes('"uuid":"late"'),
      "the late prompt's identity annotation to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  now = at + 6_000
  // The first restore of the next process fails, so its pages read the late prompt from the
  // transcript rather than from its ring.
  await rename(projects, staged)
  await writeFile(projects, "")
  const restarted = running(undefined, SESSION, options)
  const read = async (before: string | null | undefined, reply: string) => {
    if (typeof before !== "string") throw new Error(`Expected a cursor to read ${reply} with`)
    await restarted.control(SESSION, historyRequest(before), reply)
    await waitFor(async () => restarted.answered(reply) !== undefined, reply)
    const answer = restarted.answered(reply)
    if (answer === undefined) throw new Error(`Expected an answer on ${reply}`)
    return answer
  }
  try {
    await restarted.control(SESSION, watchRequest)
    await restarted.control(SESSION, replayRequest, "_INBOX.fallback")
    await waitFor(
      async () => restarted.answered("_INBOX.fallback") !== undefined,
      "the replay after a failed restore",
    )
    await rename(projects, join(configDir, "blocked-projects"))
    await rename(staged, projects)
    const first = await read(restarted.answered("_INBOX.fallback")?.earlier, "_INBOX.first-page")
    expect(placed(first.frames)).toEqual([{ at: at + 4_001, id: "u:late" }])
    const second = await read(first.earlier, "_INBOX.second-page")
    expect(placed(second.frames)).toEqual([{ at: at + 4_000, id: "u:newer" }])
    const third = await read(second.earlier, "_INBOX.third-page")
    expect(placed(third.frames)).toEqual([{ at, id: "u:older" }])
    expect(third.earlier).toBeUndefined()

    // The restore the next watch makes gives the prompt the same position, so the same cursor.
    await restarted.control(SESSION, watchRequest)
    await restarted.control(SESSION, replayRequest, "_INBOX.restored-after")
    await waitFor(
      async () => restarted.answered("_INBOX.restored-after") !== undefined,
      "the replay of the restored transcript",
    )
    const restored = restarted.answered("_INBOX.restored-after")
    expect(placed(restored?.frames ?? [])).toEqual([{ at: at + 4_001, id: "u:late" }])
    expect(restored?.earlier).toBe(first.earlier)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

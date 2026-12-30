import { expect, jest, spyOn, test } from "bun:test"
import * as fs from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_REPLAY_WAIT_MS,
  type AgentStreamFrame,
  agentStreamControlSubject,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { settledInRealTime } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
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

// If this test fails because it is brittle, delete it.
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

test("a failed native restore replays the live ring and a later watch retries it", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const project = join(projects, "-workspace")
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

async function writeReplayTranscript(configDir: string, sessionId: string, uuid: string) {
  const directory = join(configDir, "projects", "-workspace")
  const path = join(directory, `${sessionId}.jsonl`)
  await mkdir(directory, { recursive: true })
  const row = {
    message: { content: [{ text: `Native prompt ${uuid}.`, type: "text" }], role: "user" },
    parentUuid: null,
    sessionId,
    timestamp: "2026-01-01T00:00:00.000Z",
    type: "user",
    uuid,
  }
  await writeFile(path, `${JSON.stringify(row)}\n`)
  return path
}

interface NativeReadGate {
  readonly path: string
  readonly opened: PromiseWithResolvers<void>
  readonly release: PromiseWithResolvers<Error | undefined>
}

function nativeReadGate(path: string): NativeReadGate {
  return {
    path,
    opened: Promise.withResolvers<void>(),
    release: Promise.withResolvers<Error | undefined>(),
  }
}

function holdNativeReads(...gates: readonly NativeReadGate[]) {
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const gate = gates.find(({ path }) => args[0] === path)
    if (gate !== undefined) {
      gate.opened.resolve()
      const error = await gate.release.promise
      if (error !== undefined) throw error
    }
    return realOpen(...args)
  })
  return () => {
    for (const gate of gates) gate.release.resolve(new Error("the test ended"))
    opens.mockRestore()
  }
}

function holdFollowerUntilAbort(_configDir: string, _session: string, signal: AbortSignal) {
  const { promise, reject } = Promise.withResolvers<string>()
  signal.addEventListener("abort", () => reject(signal.reason), { once: true })
  return promise
}

test("T15e the first replay waits for native restore before arming and returns restored rows", async () => {
  const configDir = temp()
  const native = nativeReadGate(await writeReplayTranscript(configDir, SESSION, "restored"))
  const releaseReads = holdNativeReads(native)
  const live = running(undefined, SESSION, {
    transcript: { configDir, discover: holdFollowerUntilAbort, sessionId: SESSION },
  })
  try {
    const inbox = "_INBOX.first-replay"
    await live.control(SESSION, replayRequest, inbox)
    await settled("the first replay opening its native transcript", native.opened.promise)
    expect(live.nats.repliesOn(inbox)).toEqual([])
    expect(live.frames(SESSION)).toEqual([])

    native.release.resolve(undefined)
    const replay = await until("the first replay with restored rows", () => live.answered(inbox))
    expect(replay).toMatchObject({ session_id: SESSION, v: AGENT_STREAM_PROTOCOL })
    expect(conversationFrames(replay.frames).map(({ message }) => message)).toMatchObject([
      {
        id: "u:restored",
        parts: [{ text: "Native prompt restored.", type: "text" }],
        role: "user",
      },
    ])
    expect(live.nats.repliesOn(inbox)).toHaveLength(1)
  } finally {
    live.runner.stop()
    live.mod.close()
    releaseReads()
  }
})

test("T15e a native restore past the replay deadline sends an empty reply and one newer recovery notice", async () => {
  const configDir = temp()
  const native = nativeReadGate(await writeReplayTranscript(configDir, SESSION, "restored"))
  const releaseReads = holdNativeReads(native)
  const live = running(undefined, SESSION, {
    transcript: { configDir, discover: holdFollowerUntilAbort, sessionId: SESSION },
  })
  const notices = () =>
    live.frames(SESSION).filter(({ kind }) => (kind as string) === "replay-needed")
  try {
    const inbox = "_INBOX.expired-replay"
    let priorNotice: number
    jest.useFakeTimers()
    const clock = spyOn(performance, "now").mockReturnValue(0)
    try {
      await live.control(SESSION, watchRequest)
      await settledInRealTime("the watch opening its native transcript", native.opened.promise)
      expect(notices()).toHaveLength(1)
      const [announced] = notices()
      if (announced === undefined) throw new Error("Expected the watch's replay-needed notice")
      priorNotice = announced.seq

      await live.control(SESSION, replayRequest, inbox)
      clock.mockReturnValue(AGENT_STREAM_REPLAY_WAIT_MS - 1)
      jest.advanceTimersByTime(AGENT_STREAM_REPLAY_WAIT_MS - 1)
      await settle()
      expect(live.nats.repliesOn(inbox)).toEqual([])

      clock.mockReturnValue(AGENT_STREAM_REPLAY_WAIT_MS)
      jest.advanceTimersByTime(1)
      await settle()
      expect(live.answered(inbox)).toEqual({
        frames: [],
        session_id: SESSION,
        transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
        v: AGENT_STREAM_PROTOCOL,
      })
      expect(notices().map(({ seq }) => seq)).toEqual([priorNotice])
    } finally {
      clock.mockRestore()
      jest.useRealTimers()
    }

    native.release.resolve(undefined)
    const recovered = await until("the replay-needed notice after restore", () =>
      notices().find(({ seq }) => seq > priorNotice),
    )
    const followup = "_INBOX.recovered-replay"
    await live.control(SESSION, replayRequest, followup)
    const replay = await until("the replay after the recovery notice", () =>
      live.answered(followup),
    )
    expect(replay).toMatchObject({ session_id: SESSION, unwatchedThrough: recovered.seq })
    expect(conversationFrames(replay.frames).map(({ message }) => message.id)).toEqual([
      "u:restored",
    ])
    expect(notices().map(({ seq }) => seq)).toEqual([priorNotice, recovered.seq])
    expect(live.nats.repliesOn(inbox)).toHaveLength(1)
  } finally {
    live.runner.stop()
    live.mod.close()
    releaseReads()
  }
})

test("T15e stale native readiness cannot arm or publish on the same route after a clear", async () => {
  const configDir = temp()
  const oldNative = nativeReadGate(await writeReplayTranscript(configDir, SESSION, "old"))
  const newNative = nativeReadGate(await writeReplayTranscript(configDir, CLEARED, "new"))
  const releaseReads = holdNativeReads(oldNative, newNative)
  const route = "fixed-envoy-route"
  const subject = agentStreamControlSubject(route)
  const live = running(undefined, route, {
    followsSessionId: false,
    transcript: { configDir, discover: holdFollowerUntilAbort, sessionId: SESSION },
  })
  try {
    const subscription = live.nats.subscriptions.get(subject)
    expect(subscription).toBeDefined()
    const stale = "_INBOX.stale-replay"
    const current = "_INBOX.new-replay"
    await live.control(route, replayRequest, stale)
    await settled("the old replay opening its transcript", oldNative.opened.promise)
    expect(live.nats.repliesOn(stale)).toEqual([])

    live.mod.moveSession(CLEARED)
    await live.control(route, replayRequest, current)
    await settled("the new replay opening its transcript", newNative.opened.promise)
    expect(live.nats.subscriptions.get(subject)).toBe(subscription)
    const before = live.frames(route)

    oldNative.release.resolve(new Error("the old transcript could not be opened"))
    await settle()
    expect(live.nats.repliesOn(stale)).toEqual([])
    expect(live.nats.repliesOn(current)).toEqual([])
    expect(live.frames(route)).toEqual(before)
    await live.control(route, historyRequest(AGENT_STREAM_HISTORY_PROBE), "_INBOX.unarmed-probe")
    expect(live.nats.repliesOn("_INBOX.unarmed-probe")).toEqual([])

    newNative.release.resolve(undefined)
    const replay = await until("the replay on the new conversation", () => live.answered(current))
    expect(replay).toMatchObject({ conversation: { id: CLEARED }, session_id: route })
    expect(conversationFrames(replay.frames).map(({ message }) => message.id)).toEqual(["u:new"])
    await live.control(route, historyRequest(AGENT_STREAM_HISTORY_PROBE), "_INBOX.armed-probe")
    expect(live.answered("_INBOX.armed-probe")).toMatchObject({
      kind: "history",
      session_id: route,
    })
    expect(live.nats.repliesOn(stale)).toEqual([])
  } finally {
    live.runner.stop()
    live.mod.close()
    releaseReads()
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
    await settled("the native restore opening the old transcript", openingOld.promise)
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

// If this test fails because it is brittle, delete it.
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
      transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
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
      await settled("the history page's callback starting", reading.promise)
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
  150_000,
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
    const third =
      second.earlier === undefined ? undefined : await read(second.earlier, "_INBOX.third-page")
    expect(placed([...(third?.frames ?? []), ...second.frames])).toEqual([
      { at, id: "u:older" },
      { at: at + 4_000, id: "u:newer" },
    ])
    expect(third?.earlier).toBeUndefined()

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

test.each(["replay", "history"] as const)(
  "T15e a same-route clear after the %s producer settles discards the reply",
  async (kind) => {
    const configDir = temp()
    const native = nativeReadGate(await writeReplayTranscript(configDir, SESSION, "restored"))
    const releaseReads = holdNativeReads(native)
    const route = "fixed-send-route"
    const live = running(undefined, route, {
      followsSessionId: false,
      transcript: { configDir, discover: holdFollowerUntilAbort, sessionId: SESSION },
    })
    const moved = Promise.withResolvers<void>()
    function move(answer: string | undefined): void {
      expect(answer).toBeString()
      live.mod.moveSession(CLEARED)
      moved.resolve()
    }
    const requestReplay = AgentStreamPublisher.prototype.requestReplay
    const historyReply = AgentStreamPublisher.prototype.historyReply
    const spy =
      kind === "replay"
        ? spyOn(AgentStreamPublisher.prototype, "requestReplay").mockImplementation(function (
            this: AgentStreamPublisher,
            session: string,
          ) {
            const result = requestReplay.call(this, session)
            if (!(result instanceof Promise))
              throw new Error("Expected a replay waiting on restore")
            queueMicrotask(() => void result.then(move))
            return result
          })
        : spyOn(AgentStreamPublisher.prototype, "historyReply").mockImplementation(async function (
            this: AgentStreamPublisher,
            ...args: Parameters<typeof historyReply>
          ) {
            const answer = await historyReply.apply(this, args)
            move(answer)
            return answer
          })
    try {
      const before = live.nats.subscriptions.get(agentStreamControlSubject(route))
      expect(before).toBeDefined()
      const inbox = "_INBOX.before-clear"
      if (kind === "replay") {
        await live.control(route, replayRequest, inbox)
        await settled("the old replay waiting on native restore", native.opened.promise)
        native.release.resolve(undefined)
      } else {
        await live.control(route, watchRequest)
        await settled("the watch waiting on native restore", native.opened.promise)
        native.release.resolve(undefined)
        await live.control(route, historyRequest(AGENT_STREAM_HISTORY_PROBE), inbox)
      }
      await settled("the producer finishing before the clear", moved.promise)
      await settle()
      expect(live.nats.subscriptions.get(agentStreamControlSubject(route))).toBe(before)
      expect(live.nats.repliesOn(inbox)).toEqual([])
    } finally {
      spy.mockRestore()
      live.runner.stop()
      live.mod.close()
      releaseReads()
    }
  },
)

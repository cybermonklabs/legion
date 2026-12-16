import { expect, test } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { span, until } from "@legion/test-fixtures/wait"
import { createClaudePromptFrames } from "../src/claude-transcript"
import { inboxUserUUID } from "../src/inbox-uuid"
import {
  createPhaseHookEndpoint,
  type PhaseHookEndpoint,
  paneReminderLog,
  phaseStallFile,
} from "../src/legion-phase-hook"
import { markUpdateAnswered, updateAnsweredMarked } from "../src/update-answered-marker"

// What a prompt moves in the phase hook's record waits for the transcript row of its submission
// (`../src/legion-phase-hook`): Claude Code hands each submission's hooks a `prompt_id` that the
// user row it writes after those hooks carries as `promptId`, with the input frames the
// submission holds as the row's `uuid` and `mergedSendUuids`. Each case writes those rows into a
// real transcript the endpoint reads through the real reader (`createClaudePromptFrames`).

const scratch = temporaryDirectories("prompt-confirmation")
const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
const FRAME_A = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const FRAME_B = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
const SEEDED = {
  state: "active",
  count: 3,
  reported: true,
  reportKey: "LEGION-208:seeded",
  lastMessage: "Still here.",
}
const RESTARTED = { state: "active", count: 0, reported: false, lastMessage: "Still here." }
const WORK = "the implementing phase of LEGION-208"
const implementer: ClaimCapability = {
  sessionID: SESSION,
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  secret: "U2VjcmV0",
  claimToken: "legion-legion-legion-208-implementer",
  generation: 1,
}
/** No timer of these comes due inside a case unless the case asks for the quick rhythm. */
const SLOW = {
  LEGION_STALL_REMINDER_MS: "600000",
  LEGION_STALL_WAITING_MS: "600000",
  LEGION_STALL_RESUME_MS: "600000",
  LEGION_STALL_ARCHITECT_AFTER: "9",
}
const QUICK = { ...SLOW, LEGION_STALL_REMINDER_MS: "20", LEGION_STALL_WAITING_MS: "80" }

interface Files {
  readonly config: string
  readonly transcript: string
  readonly record: string
  readonly state: string
}

async function files(options: { record?: object; marked?: boolean } = {}): Promise<Files> {
  const config = scratch()
  const project = join(config, "projects", "-work")
  await mkdir(project, { recursive: true })
  const at = {
    config,
    transcript: join(project, `${SESSION}.jsonl`),
    record: phaseStallFile(config, SESSION),
    state: join(config, "dispatch-state", SESSION),
  }
  await writeFile(at.transcript, "")
  if (options.record !== undefined) await writeFile(at.record, JSON.stringify(options.record))
  if (options.marked === true) markUpdateAnswered(at.state)
  return at
}

/** Claude Code's user row for the submission of `promptId`, holding `frames`: the last is the
 *  row's own uuid, the earlier ones a fold merged into it. */
async function saved(at: Files, promptId: string, frames: readonly string[]): Promise<void> {
  const uuid = frames.at(-1)
  const merged = frames.slice(0, -1)
  await appendFile(
    at.transcript,
    `${JSON.stringify({
      type: "user",
      sessionId: SESSION,
      uuid,
      promptId,
      ...(merged.length === 0 ? {} : { mergedSendUuids: merged }),
      message: { role: "user", content: [{ type: "text", text: "Implement it." }] },
    })}\n`,
  )
}

interface Server {
  readonly endpoint: PhaseHookEndpoint
  /** The inbox lines this endpoint wrote: each one's text and the input frame it becomes. */
  readonly inbox: readonly { readonly text: string; readonly frame: string }[]
  readonly lines: readonly string[]
}

function server(
  at: Files,
  options: {
    claim?: ClaimCapability
    env?: Record<string, string>
    frames?: () => Promise<ReadonlyMap<string, readonly string[]>>
  } = {},
): Server {
  const inbox: { text: string; frame: string }[] = []
  const lines: string[] = []
  const frames = createClaudePromptFrames()
  const endpoint = createPhaseHookEndpoint({
    stateFile: at.record,
    claim: () => options.claim,
    booted: new Promise<void>(() => undefined),
    firstTurnStarted: () => undefined,
    sessionStateDirectory: () => at.state,
    promptFrames: options.frames ?? (() => frames(at.config, SESSION)),
    readOwed: async () => ({ owes: true, work: WORK }),
    reportNews: async () => {
      throw new Error("no wait was declared in this case")
    },
    reportActivity: async () => undefined,
    inbox: async (text, eventId) => {
      inbox.push({ text, frame: inboxUserUUID(eventId) })
    },
    publish: undefined,
    env: { LEGION_PROJECT: "legion", ...(options.env ?? SLOW) },
    log: paneReminderLog((line) => lines.push(line)),
  })
  return { endpoint, inbox, lines }
}

async function raw(at: Files): Promise<Record<string, unknown>> {
  return JSON.parse(await readFile(at.record, "utf8")) as Record<string, unknown>
}

/** The reminder's own record: what the shared machine keeps, without the prompts the endpoint
 *  keeps beside it. */
async function entry(at: Files): Promise<Record<string, unknown>> {
  const { pendingPrompts: _p, countedFrames: _c, ownFrames: _o, ...shared } = await raw(at)
  return shared
}

async function confirmed(at: Files, promptId: string): Promise<void> {
  await until(`the submission of ${promptId} to be confirmed`, async () => {
    const pending = (await raw(at))["pendingPrompts"]
    return !Array.isArray(pending) || !pending.some((each) => each?.promptId === promptId)
  })
}

const prompt = (endpoint: PhaseHookEndpoint, promptId: string) =>
  endpoint.handle({ event: "UserPromptSubmit", promptId })

test("a prompt moves nothing until the row of its own submission confirms it, and a row under another prompt id confirms nothing", async () => {
  const at = await files({ record: SEEDED, marked: true })
  const { endpoint } = server(at, { claim: implementer })
  try {
    expect(await prompt(endpoint, "prompt-1")).toEqual({})
    expect(await entry(at)).toEqual(SEEDED)
    expect(updateAnsweredMarked(at.state)).toBe(true)

    await saved(at, "prompt-other", [FRAME_B])
    expect(
      await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error" }),
    ).toEqual({})
    expect(await entry(at)).toEqual(SEEDED)
    expect(updateAnsweredMarked(at.state)).toBe(true)

    await saved(at, "prompt-1", [FRAME_A])
    await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error" })
    expect(await entry(at)).toEqual(RESTARTED)
    expect(updateAnsweredMarked(at.state)).toBe(false)
  } finally {
    endpoint.stop()
  }
})

test("a prompt's row is looked for while its turn runs, so the marker is gone before the turn ends", async () => {
  const at = await files({ record: SEEDED, marked: true })
  const { endpoint } = server(at, { claim: implementer })
  try {
    await prompt(endpoint, "prompt-1")
    await saved(at, "prompt-1", [FRAME_A])
    await until("the confirmed prompt's marker removal", () => !updateAnsweredMarked(at.state))
    expect(await entry(at)).toEqual(RESTARTED)
  } finally {
    endpoint.stop()
  }
})

test("a hook call naming no prompt id keeps nothing, and moves nothing", async () => {
  const at = await files({ record: SEEDED, marked: true })
  const { endpoint, lines } = server(at, { claim: implementer })
  try {
    expect(await endpoint.handle({ event: "UserPromptSubmit" })).toEqual({})
    await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error" })
    expect(await entry(at)).toEqual(SEEDED)
    expect(updateAnsweredMarked(at.state)).toBe(true)
    expect(lines.filter((line) => line.includes("named no prompt id"))).toHaveLength(1)
  } finally {
    endpoint.stop()
  }
})

test("the submission of the endpoint's own reminder moves no count", async () => {
  const at = await files({ record: { state: "active", count: 1, reported: false } })
  const { endpoint, inbox } = server(at, { claim: implementer, env: QUICK })
  try {
    expect(await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })).toEqual(
      {},
    )
    const reminder = await until("the timer's reminder", () => inbox[0])
    const before = await entry(at)
    expect(before).toEqual({
      state: "active",
      count: 2,
      reported: false,
      lastMessage: "Still here.",
    })
    await prompt(endpoint, "reminder-prompt")
    await saved(at, "reminder-prompt", [reminder.frame])
    await confirmed(at, "reminder-prompt")
    expect(await entry(at)).toEqual(before)
  } finally {
    endpoint.stop()
  }
})

test("a fold of the endpoint's own reminder with an inbound frame starts the count again, by the frame its row merged", async () => {
  const at = await files({ record: { state: "active", count: 1, reported: false } })
  const { endpoint, inbox } = server(at, { claim: implementer, env: QUICK })
  try {
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Still here." })
    const reminder = await until("the timer's reminder", () => inbox[0])
    await prompt(endpoint, "folded-prompt")
    // The fold's row is the last frame's, the reminder; the inbound frame came first.
    await saved(at, "folded-prompt", [FRAME_A, reminder.frame])
    await confirmed(at, "folded-prompt")
    expect(await entry(at)).toEqual({
      state: "active",
      count: 0,
      reported: false,
      lastMessage: "Still here.",
    })
  } finally {
    endpoint.stop()
  }
})

test("a frame already counted counts for nothing again, under another prompt id and in another process", async () => {
  const at = await files({ record: SEEDED })
  const first = server(at, { claim: implementer })
  await prompt(first.endpoint, "prompt-1")
  await saved(at, "prompt-1", [FRAME_A])
  await confirmed(at, "prompt-1")
  expect(
    await first.endpoint.handle({ event: "Stop", lastAssistantMessage: "Done." }),
  ).toMatchObject({ decision: "block" })
  first.endpoint.stop()
  const counted = await entry(at)
  expect(counted).toMatchObject({ count: 1 })

  const second = server(at, { claim: implementer })
  try {
    await prompt(second.endpoint, "prompt-2")
    await saved(at, "prompt-2", [FRAME_A])
    await second.endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error" })
    expect(await entry(at)).toEqual(counted)
  } finally {
    second.endpoint.stop()
  }
})

test("a server that starts after its predecessor confirmed a prompt confirms it no second time", async () => {
  const at = await files({ record: SEEDED })
  const first = server(at, { claim: implementer })
  await prompt(first.endpoint, "prompt-1")
  await saved(at, "prompt-1", [FRAME_A])
  await first.endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error" })
  expect(
    await first.endpoint.handle({ event: "Stop", lastAssistantMessage: "Done." }),
  ).toMatchObject({ decision: "block" })
  first.endpoint.stop()
  const settled = await entry(at)
  expect(settled).toMatchObject({ count: 1 })

  const second = server(at, { claim: implementer })
  try {
    await second.endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error" })
    expect(await entry(at)).toEqual(settled)
  } finally {
    second.endpoint.stop()
  }
})

test("a marker a ready_for_update left between a prompt's hook and its late row survives that row, and the prompt's count applies where its hook was", async () => {
  const at = await files({ record: SEEDED })
  const { endpoint } = server(at, { claim: implementer })
  try {
    await prompt(endpoint, "prompt-1")
    markUpdateAnswered(at.state)
    endpoint.updateAnswered()
    const waiting = await entry(at)
    expect(waiting).toMatchObject({ state: "waiting", count: 0 })
    await saved(at, "prompt-1", [FRAME_A])
    await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error" })
    expect(await raw(at)).not.toHaveProperty("pendingPrompts")
    expect(await entry(at)).toEqual(waiting)
    expect(updateAnsweredMarked(at.state)).toBe(true)
  } finally {
    endpoint.stop()
  }
})

/** A record whose count is 0, so a turn's first `Stop` carries the run's reminder whether or not
 *  a reset came before it, and only where the reset applied tells two orders apart. */
const AT_ZERO = { state: "active", count: 0, reported: false, lastMessage: "Still here." }

test("a row that lands after its turn's Stop stopped waiting applies where the prompt's hook was, as a row before that Stop does", async () => {
  const settledAfter = async (rowFirst: boolean) => {
    const at = await files({ record: AT_ZERO, marked: true })
    const { endpoint } = server(at, { claim: implementer })
    try {
      await prompt(endpoint, "prompt-1")
      if (rowFirst) await saved(at, "prompt-1", [FRAME_A])
      expect(
        await endpoint.handle({ event: "Stop", lastAssistantMessage: "Started." }),
      ).toMatchObject({ decision: "block" })
      if (!rowFirst) {
        // The Stop waited out its bound and settled: its reminder is counted.
        expect(await entry(at)).toMatchObject({ count: 1 })
        expect(updateAnsweredMarked(at.state)).toBe(true)
        await saved(at, "prompt-1", [FRAME_A])
      }
      await confirmed(at, "prompt-1")
      return { entry: await entry(at), marker: updateAnsweredMarked(at.state) }
    } finally {
      endpoint.stop()
    }
  }
  const rowFirst = await settledAfter(true)
  expect(rowFirst).toEqual({
    entry: { state: "active", count: 1, reported: false, lastMessage: "Started." },
    marker: false,
  })
  expect(await settledAfter(false)).toEqual(rowFirst)
})

test("a confirmed prompt drops every prompt kept before it, whose late row then moves nothing", async () => {
  const at = await files({ record: AT_ZERO })
  const { endpoint } = server(at, { claim: implementer })
  try {
    await prompt(endpoint, "prompt-1")
    expect(
      await endpoint.handle({ event: "Stop", lastAssistantMessage: "Started." }),
    ).toMatchObject({
      decision: "block",
    })
    await prompt(endpoint, "prompt-2")
    await saved(at, "prompt-2", [FRAME_B])
    await confirmed(at, "prompt-2")
    const superseding = await entry(at)
    expect(superseding).toEqual({
      state: "active",
      count: 0,
      reported: false,
      lastMessage: "Started.",
    })
    expect(await raw(at)).not.toHaveProperty("pendingPrompts")
    await saved(at, "prompt-1", [FRAME_A])
    await endpoint.handle({ event: "StopFailure", lastAssistantMessage: "API Error" })
    expect(await entry(at)).toEqual(superseding)
  } finally {
    endpoint.stop()
  }
})

test("a StopFailure reads the transcript once and waits for no row, where a Stop reads again until its prompt's row comes", async () => {
  /** Each read of the transcript, answered by the case. */
  const heldReads = () => {
    const reads: ((frames: ReadonlyMap<string, readonly string[]>) => void)[] = []
    const frames = () => {
      const { promise, resolve } = Promise.withResolvers<ReadonlyMap<string, readonly string[]>>()
      reads.push(resolve)
      return promise
    }
    return { reads, frames }
  }

  const failing = heldReads()
  const failureAt = await files({ record: SEEDED })
  const failure = server(failureAt, { claim: implementer, frames: failing.frames })
  try {
    await prompt(failure.endpoint, "prompt-1")
    // The look that follows the hook reads first, and is left unanswered: no later look runs.
    await until("the look after the hook", () => failing.reads.length === 1)
    const answered = failure.endpoint.handle({ event: "StopFailure", lastAssistantMessage: "Err" })
    await until("the StopFailure's read", () => failing.reads.length === 2)
    failing.reads[1]?.(new Map())
    expect(await answered).toEqual({})
    expect(failing.reads).toHaveLength(2)
    expect((await raw(failureAt))["pendingPrompts"]).toEqual([
      expect.objectContaining({ promptId: "prompt-1" }),
    ])
  } finally {
    failure.endpoint.stop()
  }

  const stopping = heldReads()
  const stopAt = await files({ record: SEEDED })
  const stop = server(stopAt, { claim: implementer, frames: stopping.frames })
  try {
    await prompt(stop.endpoint, "prompt-1")
    await until("the look after the hook", () => stopping.reads.length === 1)
    const answered = stop.endpoint.handle({ event: "Stop", lastAssistantMessage: "Started." })
    await until("the Stop's read", () => stopping.reads.length === 2)
    stopping.reads[1]?.(new Map())
    await until("the Stop's read again", () => stopping.reads.length === 3)
    stopping.reads[2]?.(new Map([["prompt-1", [FRAME_A]]]))
    expect(await answered).toMatchObject({ decision: "block" })
    expect(await entry(stopAt)).toMatchObject({ count: 1, reported: false })
  } finally {
    stop.endpoint.stop()
  }
})

test("after a Stop waited out its bound on a transcript that read, later Stops read once and wait for no row, until a row confirms a prompt again", async () => {
  /** Every read of the transcript, in order: each is answered by the case, or at once with no row
   *  while `atOnce` holds. */
  const reads: ((frames: ReadonlyMap<string, readonly string[]>) => void)[] = []
  let atOnce = false
  const frames = () => {
    const { promise, resolve } = Promise.withResolvers<ReadonlyMap<string, readonly string[]>>()
    reads.push(resolve)
    if (atOnce) resolve(new Map())
    return promise
  }
  const at = await files({ record: AT_ZERO })
  const { endpoint } = server(at, { claim: implementer, frames })
  try {
    await prompt(endpoint, "prompt-1")
    // The look that follows each hook reads first, and is left unanswered: no later look runs.
    await until("the look after the first hook", () => reads.length === 1)
    atOnce = true
    await endpoint.handle({ event: "Stop", lastAssistantMessage: "Started." })
    atOnce = false

    await prompt(endpoint, "prompt-2")
    const lookAfterSecond = reads.length
    await until("the look after the second hook", () => reads.length === lookAfterSecond + 1)
    const second = endpoint.handle({ event: "Stop", lastAssistantMessage: "Carried on." })
    await until("the second Stop's read", () => reads.length === lookAfterSecond + 2)
    reads[lookAfterSecond + 1]?.(new Map())
    await second
    expect(reads).toHaveLength(lookAfterSecond + 2)

    // A row confirms a prompt again, and the next Stop waits for its own prompt's row once more.
    reads[lookAfterSecond]?.(new Map([["prompt-2", [FRAME_B]]]))
    await confirmed(at, "prompt-2")
    await prompt(endpoint, "prompt-3")
    const lookAfterThird = reads.length
    await until("the look after the third hook", () => reads.length === lookAfterThird + 1)
    const third = endpoint.handle({ event: "Stop", lastAssistantMessage: "Done." })
    await until("the third Stop's read", () => reads.length === lookAfterThird + 2)
    reads[lookAfterThird + 1]?.(new Map())
    await until("the third Stop reading again", () => reads.length === lookAfterThird + 3)
    reads[lookAfterThird + 2]?.(new Map([["prompt-3", [FRAME_A]]]))
    await third
    expect(await raw(at)).not.toHaveProperty("pendingPrompts")
  } finally {
    endpoint.stop()
  }
})

test("a Stop whose transcript read fails stops waiting at that read and settles", async () => {
  const reads: { reject: (error: Error) => void }[] = []
  const frames = () => {
    const { promise, reject } = Promise.withResolvers<ReadonlyMap<string, readonly string[]>>()
    reads.push({ reject })
    return promise
  }
  const at = await files({ record: AT_ZERO })
  const { endpoint } = server(at, { claim: implementer, frames })
  try {
    await prompt(endpoint, "prompt-1")
    // The look that follows the hook reads first, and is left unanswered: no later look runs.
    await until("the look after the hook", () => reads.length === 1)
    const answered = endpoint.handle({ event: "Stop", lastAssistantMessage: "Started." })
    await until("the Stop's read", () => reads.length === 2)
    reads[1]?.reject(new Error("the transcript could not be read"))
    expect(await answered).toMatchObject({ decision: "block" })
    expect(reads).toHaveLength(2)
    expect((await raw(at))["pendingPrompts"]).toEqual([
      expect.objectContaining({ promptId: "prompt-1" }),
    ])
  } finally {
    endpoint.stop()
  }
})

test("a prompt whose row has not come confirms nothing for a pane with no claim, and its row removes the marker there too", async () => {
  const at = await files({ record: SEEDED, marked: true })
  const { endpoint } = server(at)
  try {
    await prompt(endpoint, "prompt-1")
    await span(300, "three looks for a row that has not come")
    expect(updateAnsweredMarked(at.state)).toBe(true)
    await saved(at, "prompt-1", [FRAME_A])
    await until("the confirmed prompt's marker removal", () => !updateAnsweredMarked(at.state))
    expect(await entry(at)).toEqual(SEEDED)
  } finally {
    endpoint.stop()
  }
})

test("the frames of a submission are its row's uuid and every merged frame, and no tool result, context row or subagent row under its prompt id adds one", async () => {
  const at = await files()
  const read = createClaudePromptFrames()
  await saved(at, "folded", [FRAME_A, FRAME_B])
  const sameId = (extra: object) =>
    appendFile(
      at.transcript,
      `${JSON.stringify({ type: "user", sessionId: SESSION, promptId: "folded", ...extra })}\n`,
    )
  await sameId({
    uuid: "tool-result-row",
    sourceToolAssistantUUID: "assistant-row",
    toolUseResult: { stdout: "done" },
    message: {
      role: "user",
      content: [{ type: "tool_result", tool_use_id: "t", content: "done" }],
    },
  })
  await sameId({ uuid: "meta-row", isMeta: true, message: { role: "user", content: "context" } })
  await sameId({
    uuid: "sidechain-row",
    isSidechain: true,
    message: { role: "user", content: [{ type: "text", text: "a subagent's task" }] },
  })
  expect(await read(at.config, SESSION)).toEqual(new Map([["folded", [FRAME_A, FRAME_B]]]))
})

test("a read after an append finds the appended row, and a transcript rewritten under it is read afresh", async () => {
  const at = await files()
  const read = createClaudePromptFrames()
  await saved(at, "first", [FRAME_A])
  expect(await read(at.config, SESSION)).toEqual(new Map([["first", [FRAME_A]]]))
  await saved(at, "second", [FRAME_B])
  expect(await read(at.config, SESSION)).toEqual(
    new Map([
      ["first", [FRAME_A]],
      ["second", [FRAME_B]],
    ]),
  )
  await writeFile(at.transcript, "")
  await saved(at, "rewritten", [FRAME_B])
  expect(await read(at.config, SESSION)).toEqual(new Map([["rewritten", [FRAME_B]]]))
  await expect(read(at.config, "f00df00d-0000-4000-8000-000000000000")).rejects.toThrow(
    "this session's native transcript could not be found",
  )
})

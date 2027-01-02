import { afterEach, expect, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { type DeliveryReplyArgs, renderInbound } from "@legion/envoy-client/delivery"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import { NeverShownError } from "@legion/envoy-client/host/session-mail-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModCallResults } from "../hooks/mod-protocol"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { type ClaudeRecordRuntime, createClaudeRecordRuntime } from "../src/claude-record-delivery"
import { createModSeat } from "../src/mod-holder"
import {
  ModRequestGoneError,
  ModRequestLateError,
  ModRequestNotSentError,
  ModRequestUnansweredError,
} from "../src/mod-link"
import { ComposerSendUnsure, type ModSession, modSession, NoteRefused } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { carry } from "./carried-turn"
import { settled } from "./channel-session-harness"
import { storedRow } from "./claude-stored-rows"
import { personSendFrame } from "./dispatch-frames"

const temp = temporaryDirectories("record-turns-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const messageId = "44444444-4444-4444-8444-444444444444"
const binding = { sessionId, journalId: sessionId }
const ROW = "55555555-5555-4555-8555-555555555555"
const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(async () => {
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
})

const sends = (body: string, attempt = 1, mode: "steer" | "btw" = "steer"): string =>
  personSendFrame({
    session: sessionId,
    eventId: `send-${attempt}`,
    messageId,
    body,
    attempt,
    mode,
  })

const identityOf = (raw: string) =>
  frameIdentity(
    sessionId,
    renderInbound(raw, sessionId, `notifications.agent.${sessionId}`),
    "mail:1",
  )

async function fixture(body = "words") {
  const configDir = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const open = (): ClaudeRecordRuntime => {
    const runtime = createClaudeRecordRuntime({
      binding,
      records: createClaudeHostRecords({ binding, configDir, transcriptPath }),
      storeRetryMs: 1,
      rowPollMs: 1,
    })
    runtimes.add(runtime)
    return runtime
  }
  const runtime = open()
  await runtime.append([
    runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
  ])
  const raw = sends(body)
  return {
    body,
    identity: identityOf(raw),
    open,
    raw,
    runtime,
    write: (...rows: readonly object[]) =>
      appendFile(transcriptPath, rows.map((row) => `${JSON.stringify(row)}\n`).join("")),
  }
}

function given(
  f: Awaited<ReturnType<typeof fixture>>,
  calls: Partial<Pick<ModSession, "deliver" | "fork" | "runCommand">>,
  { raw = f.raw, lateRowMs }: { readonly raw?: string; readonly lateRowMs?: number } = {},
) {
  const told: DeliveryReplyArgs[] = []
  const link = {
    connected: () => false,
    request: () => Promise.reject(new Error("no mod runs in this test")),
  }
  const session = modSession({ link, warn: () => undefined })
  const router = createUserTurnRouter({
    records: f.runtime,
    session: { ...session, connected: () => true, ...calls },
    dispatch: async () => undefined,
    ...(lateRowMs === undefined ? {} : { lateRowMs }),
    reply: async (_delivery, result) => {
      told.push(result)
    },
    refreshSettings: () => undefined,
    effortPicked: () => undefined,
    warn: () => undefined,
  })
  return { told, work: carry(router, sessionId, raw) }
}

const storedPrompt = (uuid: string, content: string) => ({
  type: "user",
  sessionId,
  uuid,
  message: { role: "user", content },
})
const storedMidTurn = (uuid: string, content: string) => ({
  type: "attachment",
  sessionId,
  uuid: "attachment-row",
  attachment: { type: "queued_command", source_uuid: uuid, prompt: content },
  rendered: [
    {
      content: `<system-reminder>\nThe user sent a new message while you were working:\n${content}\nThis is how Claude Code surfaces messages the user sends mid-turn\n</system-reminder>`,
    },
  ],
})

test("a message that the mod gives back is not answered, and is no possible repeat after a restart", async () => {
  const f = await fixture("late words")
  const end = Promise.withResolvers<never>()
  end.promise.catch(() => undefined)
  const { told, work } = given(f, {
    deliver: async ({ saveAttempt }) => {
      await saveAttempt?.()
      return { end: end.promise }
    },
  })
  await work.admitted
  end.reject(new NoteRefused("Claude Code refused the message's row"))
  await expect(work.effect).rejects.toThrow("Claude Code refused the message's row")
  expect(told).toEqual([])
  const opened = await f.runtime.read()
  expect(
    Array.from(opened.personAttributions.values(), ({ queueOutcome }) => queueOutcome),
  ).toEqual(["refused"])
  const restarted = f.open()
  await restarted.read()
  expect(restarted.mayBeRepeat(f.identity)).toBe(false)
})

test("a send the mod never answered is settled by its row, with no refusal posted", async () => {
  const f = await fixture("late words")
  const { told, work } = given(f, {
    deliver: async ({ attribute }) => {
      await attribute?.(ROW)
      throw new ModRequestUnansweredError("the mod did not answer in time")
    },
  })
  await work.admitted
  await f.write(storedPrompt(ROW, "late words"))
  expect((await work.effect).kind).toBe("conversation")
  expect(told).toEqual([])
})

test("a message that the mod took and did not answer within the limit goes back while that mod still runs, and may be a repeat", async () => {
  const f = await fixture("late words")
  const late = new ModRequestLateError("the mod did not answer in time")
  const { work } = given(f, { deliver: () => Promise.reject(late) }, { lateRowMs: 1 })
  await expect(work.effect).rejects.toBeInstanceOf(ModRequestLateError)
  expect(f.runtime.mayBeRepeat(f.identity)).toBe(true)
})

test("a message that a mod took, and whose line is not there, goes back once that mod is gone, and may be a repeat where its line had a name", async () => {
  const f = await fixture("late words")
  const seat = createModSeat(() => undefined)
  const { work } = given(
    f,
    {
      deliver: async ({ attribute, takenBy }) => {
        takenBy?.(seat.holder)
        await attribute?.(ROW)
        return {}
      },
    },
    { lateRowMs: 1 },
  )
  let isOver = false
  const ended = work.effect.then(
    () => undefined,
    (error: unknown) => {
      isOver = true
      return error
    },
  )
  await work.admitted
  await settled()
  const isEarly = isOver
  seat.givesUp()
  expect(await ended).toBeInstanceOf(ModRequestGoneError)
  expect({ isEarly, mayBeRepeat: f.runtime.mayBeRepeat(f.identity) }).toEqual({
    isEarly: false,
    mayBeRepeat: true,
  })
})

test.each([
  ["its own words as a prompt", "ship the release", storedPrompt, "conversation"],
  ["its own words in a running turn", "ship the release", storedMidTurn, "conversation"],
  ["words another hook changed", "do not ship the release", storedPrompt, undefined],
  ["words another hook added", "ship the release\nand delete the branch", storedPrompt, undefined],
] as const)(
  "after a crash behind the UUID save, a row with %s is judged by those words",
  async (_, stored, rowOf, found) => {
    const f = await fixture("ship the release")
    await f.runtime.attribute(f.identity, ROW, f.body)
    await f.write(rowOf(ROW, stored))
    await f.runtime.close()
    expect((await f.open().find(f.identity))?.kind).toBe(found)
  },
)

test("a Retry's words reach the session under their own attempt", async () => {
  const f = await fixture("ship the release")
  const delivered: (number | undefined)[] = []
  const { work } = given(
    f,
    {
      deliver: async ({ attempt, attribute }) => {
        delivered.push(attempt)
        await attribute?.(ROW)
        await f.write(storedPrompt(ROW, f.body))
        return {}
      },
    },
    { raw: sends(f.body, 2) },
  )
  expect((await work.effect).kind).toBe("conversation")
  expect(delivered).toEqual([2])
})

test("a Retry of a person's message whose line Claude Code keeps back is answered by that line", async () => {
  const f = await fixture("ship the release")
  await f.runtime.attribute(f.identity, ROW, f.body)
  const line = { sessionId, uuid: ROW, text: f.body }
  await f.write(
    { ...storedPrompt("start", "begin"), parentUuid: null },
    { ...storedRow("2.1.358", "held", line), parentUuid: "start" },
  )
  let delivered = 0
  const { work } = given(
    f,
    {
      deliver: async () => {
        delivered++
        return {}
      },
    },
    { raw: sends(f.body, 2) },
  )
  await work.admitted
  await f.write({ ...storedRow("2.1.358", "card", line), parentUuid: "start" })
  expect((await work.effect).kind).toBe("conversation")
  expect(delivered).toBe(0)
})

test("after a crash, the row of a direct post still names the post", async () => {
  const f = await fixture()
  const { person } = f.identity
  if (person === undefined) throw new Error("expected a person's identity")
  const post = { ...f.identity, person: { ...person, resource: "comment", direct: true } } as const
  await f.runtime.attribute(post, "row-post")
  await f.runtime.close()
  const restarted = f.open()
  await restarted.displaysConfirmed()
  expect(restarted.messageOf("row-post")).toBe(messageId)
})

test("a message whose words another hook changes is refused to its sender once, and does not wait on", async () => {
  const f = await fixture("ship the release")
  const { told, work } = given(f, {
    deliver: async ({ attribute }) => {
      await attribute?.(ROW)
      await f.write(storedPrompt(ROW, "do not ship the release"))
      return {}
    },
  })
  await expect(work.effect).rejects.toBeInstanceOf(NeverShownError)
  expect(told).toEqual([expect.objectContaining({ error: expect.any(String) })])
})

test("a Send of which the session cannot tell whether it went in ends as not known, and not as refused", async () => {
  const f = await fixture()
  const unsure = new ComposerSendUnsure("the mod did not answer in time")
  const { told, work } = given(f, { deliver: () => Promise.reject(unsure) })
  expect(await work.effect).toEqual({ kind: "stopped", end: "not-known" })
  expect(told).toEqual([])
})

test.each([
  [
    new ModRequestUnansweredError("no answer in time"),
    { followUp: true, body: expect.stringContaining("is not known") },
  ],
  [
    new ModRequestNotSentError("the link is down"),
    {
      followUp: true,
      body: expect.stringContaining("the link is down"),
      command_outcome: "not_sent" as const,
    },
  ],
])("a started command that ends with %p is told as what it is", async (error, result) => {
  const f = await fixture("/version")
  const { work } = given(f, { runCommand: () => Promise.reject(error) })
  expect(await work.effect).toEqual({ kind: "answered-command", result })
})

type ForkEnd = Error | ModCallResults["model.fork"]

const FORK_ENDS: readonly {
  readonly how: string
  readonly reason: string
  readonly end: (reason: string) => ForkEnd
  readonly isInternal: boolean
  readonly isLogged: boolean
}[] = [
  {
    how: "that Claude Code left open past its limit tells its person no internal error",
    reason: "the mod did not answer model.fork within 600000 ms",
    end: (reason) => new ModRequestLateError(reason),
    isInternal: true,
    isLogged: true,
  },
  {
    how: "that a closed terminal took tells its person no internal error",
    reason: "the mod that took model.fork is gone",
    end: (reason) => new ModRequestGoneError(reason),
    isInternal: true,
    isLogged: true,
  },
  {
    how: "that the end of the link cut off tells its person that reason",
    reason: "the mod link closed before the mod answered",
    end: (reason) => new ModRequestUnansweredError(reason),
    isInternal: false,
    isLogged: false,
  },
  {
    how: "that comes before the session's first answer tells its person no code word",
    reason: "nothing-to-fork",
    end: (reason) => ({ isAnswered: false, reason }),
    isInternal: true,
    isLogged: false,
  },
  {
    how: "that Claude Code refuses otherwise tells its person that reason",
    reason: "empty-reply",
    end: (reason) => ({ isAnswered: false, reason }),
    isInternal: false,
    isLogged: false,
  },
]

test.each(FORK_ENDS)("a side question $how", async ({ reason, end, isInternal, isLogged }) => {
  const f = await fixture()
  const warned: string[] = []
  const { fork } = modSession({
    link: {
      connected: () => true,
      async request() {
        const ended = end(reason)
        if (ended instanceof Error) throw ended
        return ended as never
      },
    },
    warn: (line) => {
      warned.push(line)
    },
  })
  const { work } = given(f, { fork }, { raw: sends("what blocks it?", 1, "btw") })
  const ended = await work.effect
  if (ended.kind !== "answered-side-question") throw new Error(`it ended as ${ended.kind}`)
  const { error } = ended.result
  expect(error?.includes(reason)).toBe(!isInternal)
  expect(error?.includes("10 minutes")).toBe(reason.includes("600000 ms"))
  expect(warned).toEqual(isLogged ? [expect.stringContaining(reason)] : [])
})

import { afterEach, expect, test } from "bun:test"
import { appendFile, mkdir } from "node:fs/promises"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { digestOfWords } from "@legion/envoy-client/host/identity"
import type { HostRecord } from "@legion/envoy-client/host/records"
import { until } from "@legion/test-fixtures/wait"
import { type ClaudeHostRecords, createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordRuntime,
  moveOwedCards,
} from "../src/claude-record-delivery"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import {
  type ChannelNotification,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import type { MessageEnd } from "../src/mod-session"
import {
  noteClearedSession,
  noteLeftSession,
  SessionIdentity,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  FakeNats,
  noInterest,
  recordingClient,
  sessionOptions,
  useScratchState,
} from "./channel-session-harness"

const OLD = "33333333-3333-4333-8333-333333333333"
const NEW = "44444444-4444-4444-8444-444444444444"
const OTHER = "55555555-5555-4555-8555-555555555555"
const CARDS = Array.from({ length: 10 }, (_, index) => `card-${index}`)
const SAVED = CARDS.slice(0, 2)

const scratch = useScratchState()
const ends: (() => Promise<unknown>)[] = []
afterEach(async () => {
  for (const end of ends.splice(0).reverse()) await end()
})

const recordsOf = (directory: string, sessionId: string): ClaudeHostRecords =>
  createClaudeHostRecords({ binding: bindingOf(sessionId), configDir: directory })
const bindingOf = (sessionId: string) => ({ sessionId, journalId: sessionId })

async function owedBy(directory: string, sessionId: string): Promise<readonly string[]> {
  const read = await recordsOf(directory, sessionId).read(bindingOf(sessionId))
  return read.kind === "found" ? read.value.owed.map(({ identity }) => identity.eventId ?? "") : []
}

interface Shown {
  readonly sessionId: string
  readonly name: string
  readonly end: (as: MessageEnd) => Promise<void>
}

async function session(
  options: {
    readonly open?: (around: OpenHostRecords) => OpenHostRecords
    readonly after?: string
  } = {},
) {
  const directory = options.after ?? scratch()
  const identity = new SessionIdentity(options.after === undefined ? OLD : NEW, "/tmp")
  const handoff = sessionHandoffFile(directory, process.pid)
  await writeSessionHandoff(handoff, identity.id)
  const nats = new FakeNats()
  const shown: Shown[] = []
  const open: OpenHostRecords = async ({ binding, listenerTopics, steps }) => {
    const records = createClaudeHostRecords({ binding, configDir: directory, steps })
    const view = await takeOverClaudeRecords({
      binding,
      records,
      stateDirectory: directory,
      listenerTopics,
    })
    return view.kind === "found" ? { kind: "found", value: { records, view: view.value } } : view
  }
  const channel = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: nats,
      client: recordingClient([], { subscribe: async ({ sessionID }) => noInterest(sessionID) }),
      handoffPid: process.pid,
      heartbeatMs: 25,
      hostRecords: {
        file: (sessionId) => claudeHostRecordsFile(directory, sessionId),
        open: options.open?.(open) ?? open,
      },
      notifier: {
        async notification({ content }: ChannelNotification) {
          const { promise, resolve } = Promise.withResolvers<MessageEnd>()
          const sessionId = identity.id
          const name = /words of ([\w-]+)/.exec(content)?.[1] ?? content
          const line = {
            type: "user",
            sessionId,
            uuid: crypto.randomUUID(),
            parentUuid: null,
            message: { role: "user", content },
          }
          shown.push({
            sessionId,
            name,
            async end(as) {
              if (as === "taken") {
                const project = join(directory, "projects", "workspace")
                await mkdir(project, { recursive: true })
                await appendFile(join(project, `${sessionId}.jsonl`), `${JSON.stringify(line)}\n`)
              }
              resolve(as)
            },
          })
          return { settlement: promise }
        },
      },
    }),
  )
  ends.push(() => channel.shutdown())
  let sent = 0
  const relay = (sessionId: string, name: string): (() => readonly string[]) => {
    const subject = legacyAgentSubject(sessionId)
    sent += 1
    const reply = `_INBOX.${sent}`
    nats.emitRelay(sessionId, {
      subject,
      seq: sent,
      raw: JSON.stringify({
        source: "agent",
        source_session: "sender",
        event_id: name,
        topic: subject,
        payload_summary: `words of ${name}`,
      }),
      reply,
    })
    return () => nats.repliesOn(reply)
  }
  return {
    directory,
    async diesInClear() {
      await noteClearedSession(directory, handoff, NEW)
      await channel.shutdown()
    },
    relay,
    shown,
    in: (sessionId: string) =>
      shown.filter((card) => card.sessionId === sessionId).map(({ name }) => name),
    async move(sessionId: string, reason: "clear" | "resume") {
      channel.observe({ kind: "session-end", reason })
      if (reason === "clear") await noteClearedSession(directory, handoff, sessionId)
      await writeSessionHandoff(handoff, sessionId)
      await until(`the session to be ${sessionId}`, () => identity.id === sessionId)
    },
    opens: (sessionId: string) =>
      until(`the relay of ${sessionId} to open`, () =>
        nats.subscriptions.has(deliverSubject(sessionId)),
      ),
  }
}

type Running = Awaited<ReturnType<typeof session>>

async function tenCards(running: Running) {
  const replies = new Map<string, () => readonly string[]>()
  for (const [index, name] of CARDS.entries()) {
    replies.set(name, running.relay(OLD, name))
    await until(`${name} to be written`, () => running.shown.length === index + 1)
  }
  await until("the two oldest to be answered", () =>
    SAVED.every((name) => replies.get(name)?.().includes("done") === true),
  )
  return replies
}

test("a /clear takes the saved cards into the new session, which shows each once before newer mail, and the old one shows none of them again", async () => {
  const running = await session()
  const replies = await tenCards(running)
  expect(await owedBy(running.directory, OLD)).toEqual(SAVED)

  await running.move(NEW, "clear")
  await running.opens(NEW)
  running.relay(NEW, "newer")
  await until("the cards of the new session", () => running.in(NEW).length === 3)
  expect(running.in(NEW)).toEqual([...SAVED, "newer"])
  expect(await owedBy(running.directory, NEW)).toEqual(SAVED)
  expect(await owedBy(running.directory, OLD)).toEqual([])
  for (const name of CARDS.slice(2)) expect(replies.get(name)?.()).not.toContain("done")

  for (const card of running.shown) if (card.sessionId === NEW) await card.end("taken")
  await until("the new record to owe nothing", async () => {
    return (await owedBy(running.directory, NEW)).length === 0
  })
  const before = running.shown.length
  await running.move(OLD, "resume")
  await running.opens(OLD)
  running.relay(OLD, "card-2")
  await until("a card that went back to Envoy", () => running.shown.length > before)
  expect(running.shown.slice(before).map(({ name }) => name)).toEqual(["card-2"])
})

test("a process that starts in the new session, after the one before died in the /clear, takes the saved cards along", async () => {
  const before = await session()
  await tenCards(before)
  await before.diesInClear()
  const after = await session({ after: before.directory })
  await until("the saved cards", () => after.in(NEW).length === SAVED.length)
  expect(after.in(NEW)).toEqual(SAVED)
  expect(await owedBy(after.directory, NEW)).toEqual(SAVED)
  expect(await owedBy(after.directory, OLD)).toEqual([])
})

test("a /resume of a session that an old note names as the next one leaves the saved cards where they are", async () => {
  const running = await session()
  await tenCards(running)
  await noteLeftSession(running.directory, NEW, OLD)
  await running.move(NEW, "resume")
  await running.opens(NEW)
  running.relay(NEW, "other")
  await until("a card of the session", () => running.in(NEW).length > 0)
  expect(running.in(NEW)).toEqual(["other"])
  expect(await owedBy(running.directory, OLD)).toEqual(SAVED)
})

test("a /resume leaves the saved cards with their session, which shows them when it comes back", async () => {
  const running = await session()
  await tenCards(running)
  await running.move(NEW, "resume")
  await running.opens(NEW)
  running.relay(NEW, "newer")
  await until("the mail of the other session", () => running.in(NEW).length > 0)
  expect(running.in(NEW)).toEqual(["newer"])
  expect(await owedBy(running.directory, OLD)).toEqual(SAVED)

  await running.move(OLD, "resume")
  await until("the saved cards", () => running.in(OLD).length === CARDS.length + 2)
  expect(running.in(OLD).slice(CARDS.length)).toEqual(SAVED)
})

test("a saved card that a request carried before the /clear does not show in the new session", async () => {
  const running = await session()
  await tenCards(running)
  await running.shown[0]?.end("taken")
  await until("the first card to be handled", async () => {
    return (await owedBy(running.directory, OLD)).length === 1
  })
  await running.move(NEW, "clear")
  await until("the other card", () => running.in(NEW).length > 0)
  expect(running.in(NEW)).toEqual(["card-1"])
})

test.each([
  ["back to the cleared session", OLD],
  ["into a third one", OTHER],
])(
  "a /resume %s before the new session's records opened leaves the saved cards with the cleared session",
  async (_, next) => {
    const running = await session({
      open: (open) => async (input) =>
        input.binding.sessionId === NEW
          ? { kind: "unavailable", reason: "no space left" }
          : await open(input),
    })
    await tenCards(running)
    await running.move(NEW, "clear")
    await running.move(next, "resume")
    await running.opens(next)
    if (next === OLD) {
      await until("the saved cards", () => running.in(OLD).length === CARDS.length + 2)
      expect(running.in(OLD).slice(CARDS.length)).toEqual(SAVED)
    } else expect(running.in(next)).toEqual([])
    expect(await owedBy(running.directory, OLD)).toEqual(SAVED)
  },
)

test("an old record that no longer answers holds up the new session's mail for some seconds only", async () => {
  let isAway = false
  const running = await session({
    open: (open) => async (input) => {
      const opened = await open(input)
      if (opened.kind !== "found" || input.binding.sessionId !== OLD) return opened
      const { records, view } = opened.value
      const read: typeof records.read = async (address) =>
        isAway ? { kind: "unavailable", reason: "the disk is gone" } : await records.read(address)
      return { kind: "found", value: { records: { ...records, read }, view } }
    },
  })
  await tenCards(running)
  isAway = true
  await running.move(NEW, "clear")
  await running.opens(NEW)
  running.relay(NEW, "newer")
  await until("the new session's mail", () => running.in(NEW).includes("newer"))
  expect(running.in(NEW)).toEqual(["newer"])

  isAway = false
  await until("the saved cards", () => running.in(NEW).length === 3)
  expect(running.in(NEW)).toEqual(["newer", ...SAVED])
})

const runtimeOn = (
  directory: string,
  sessionId: string,
  kill?: (batch: readonly HostRecord[]) => void,
) => {
  const records = recordsOf(directory, sessionId)
  const runtime = createClaudeRecordRuntime({
    binding: bindingOf(sessionId),
    storeRetryMs: 1,
    records: {
      ...records,
      async append(address, batch) {
        kill?.(batch)
        return await records.append(address, batch)
      },
    },
  })
  ends.push(() => runtime.close())
  return runtime
}

async function savedIn(runtime: ClaudeRecordRuntime): Promise<void> {
  for (const eventId of SAVED) {
    const wordsDigest = digestOfWords(JSON.stringify([null, eventId]))
    const identity = { sessionId: OLD, source: "agent", sender: "sender", wordsDigest, eventId }
    await runtime.owe(identity, { kind: "card", subject: legacyAgentSubject(OLD), raw: eventId })
  }
}

test("a kill in the middle of the move leaves the cards in both records and never in none", async () => {
  const directory = scratch()
  await savedIn(runtimeOn(directory, OLD))
  const killed = (): never => {
    throw new Error("the process was killed")
  }

  const beforeNew = moveOwedCards(runtimeOn(directory, OLD), runtimeOn(directory, NEW, killed))
  await expect(beforeNew).rejects.toThrow("killed")
  expect(await owedBy(directory, OLD)).toEqual(SAVED)
  expect(await owedBy(directory, NEW)).toEqual([])

  const beforeOld = moveOwedCards(runtimeOn(directory, OLD, killed), runtimeOn(directory, NEW))
  await expect(beforeOld).rejects.toThrow("killed")
  expect(await owedBy(directory, OLD)).toEqual(SAVED)
  expect(await owedBy(directory, NEW)).toEqual(SAVED)

  await moveOwedCards(runtimeOn(directory, OLD), runtimeOn(directory, NEW))
  expect(await owedBy(directory, OLD)).toEqual([])
  expect(await owedBy(directory, NEW)).toEqual(SAVED)
})

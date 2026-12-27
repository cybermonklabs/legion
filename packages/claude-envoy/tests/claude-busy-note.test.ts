import { afterEach, expect, test } from "bun:test"
import { appendFile, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { DeliveryReplyArgs } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { readCardMark } from "@legion/envoy-client/host/card-correlation"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type {
  ModCallArguments,
  ModRowAttribution,
  ModRowAttributionAnswer,
} from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { type ClaudeHostRecords, createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
} from "../src/claude-record-delivery"
import { claudeRowText } from "../src/claude-rows"
import { createClaudeStop } from "../src/claude-stop"
import { attributeModRow, terminalNotifier } from "../src/envoy-channel-server"
import { ModRequestUnansweredError } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { openDelivery, settled } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"

const temp = temporaryDirectories("busy-note-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const TURN = "busy"
const FIRST = "44444444-4444-4444-8444-444444444444"
const SECOND = "55555555-5555-4555-8555-555555555555"
const WORDS = "ship the release   \n\n\tthen tell me when it is out  \n"

const runtimes = new Set<ClaudeRecordRuntime>()
afterEach(async () => {
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
})

interface StoredRow {
  readonly uuid: string
  readonly message: { readonly content: unknown }
}

interface Conversation {
  readonly configDir: string
  readonly transcriptPath: string
  /** Every row that shows `words`, as a person's own row or as a card. */
  showing(words: string): Promise<readonly StoredRow[]>
}

async function conversation(): Promise<Conversation> {
  const configDir = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  return {
    configDir,
    transcriptPath,
    async showing(words) {
      const said = words.trim().split("\n")[0]?.trim() ?? ""
      return (await readFile(transcriptPath, "utf8"))
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => JSON.parse(line) as StoredRow)
        .filter((row) => claudeRowText(row.message.content).includes(said))
    },
  }
}

type Attribute = (row: ModRowAttribution) => Promise<ModRowAttributionAnswer>
interface ProcessOptions {
  readonly attribute?: (host: Attribute) => Attribute
  readonly records?: (records: ClaudeHostRecords) => Partial<ClaudeHostRecords>
  readonly append?: (store: () => Promise<string>) => Promise<string>
  readonly showMs?: number
  readonly lateRowMs?: number
}

const never = (): Promise<never> => new Promise(() => undefined)

/** One Claude Code process with the plugin's mod and its server, in a turn that is still running. */
function busyProcess(at: Conversation, options: ProcessOptions = {}) {
  const records = createClaudeHostRecords({
    binding,
    configDir: at.configDir,
    transcriptPath: at.transcriptPath,
  })
  const runtime = createClaudeRecordRuntime({
    binding,
    records: { ...records, ...options.records?.(records) },
    storeRetryMs: 1,
    rowPollMs: 5,
  })
  runtimes.add(runtime)
  let appends = 0
  const engine: WriterHost = {
    async append({ message }) {
      appends += 1
      const store = async (): Promise<string> => {
        const uuid = crypto.randomUUID()
        const row = {
          type: "user",
          sessionId,
          uuid,
          timestamp: new Date().toISOString(),
          isMeta: true,
          origin: { kind: "plugin", name: "claude-envoy" },
          message: { role: "user", content: message.content },
        }
        await appendFile(at.transcriptPath, `${JSON.stringify(row)}\n`)
        return uuid
      }
      const uuid = await (options.append?.(store) ?? store())
      return { uuid, message: { ...message, isMeta: true, role: "user" } }
    },
    submit: async ({ text }) => ({ text }),
    storeGet: async () => undefined,
  }
  const asked: ModRowAttribution[] = []
  const host: Attribute = (row) =>
    attributeModRow(row, {
      sessionId,
      attribute: (arrived) => session.attributeRow(arrived),
      messageOf: (token) => session.attributedMessage(token),
      warn: () => undefined,
      stopping: () => false,
    })
  const attribute = options.attribute?.(host) ?? host
  const writer = createMessageWriter({
    engine: () => engine,
    send: () => undefined,
    sleep: () => Promise.withResolvers<void>().promise,
    sessionId: () => sessionId,
    attribute: (row) => {
      asked.push(row)
      return attribute(row)
    },
  })
  writer.turnStarted(TURN)
  const session = modSession({
    link: {
      connected: () => true,
      async request(call, args, requestOptions) {
        switch (call) {
          case "session.recorded":
            return {} as never
          case "session.state":
            return { interactive: true, idle: false, turnId: TURN, unread: writer.unread() } as never
          case "session.withdraw":
            await writer.personAppend()
            return {
              armed: writer.withdraw(args as ModCallArguments["session.withdraw"]),
            } as never
          case "session.message":
            break
          default:
            throw new Error(`${call} is no call of this test`)
        }
        const input = args as ModCallArguments["session.message"]
        const answer = writer.writeOnce(engine, input.eventId ?? "", input)
        const late = Promise.withResolvers<never>()
        const timer = setTimeout(
          () => late.reject(new ModRequestUnansweredError("the mod did not answer in time")),
          requestOptions?.timeoutMs,
        )
        return (await Promise.race([answer, late.promise]).finally(() =>
          clearTimeout(timer),
        )) as never
      },
    },
    warn: () => undefined,
    ...(options.showMs === undefined ? {} : { showMs: options.showMs }),
  })
  const told: DeliveryReplyArgs[] = []
  const router = createUserTurnRouter({
    records: runtime,
    sessionId: () => sessionId,
    state: userTurnState(join(at.configDir, "unused"), { handled: [], commands: [], rows: [] }),
    session,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async (message_id: string) => ({
          message_id,
          body: bodies.get(message_id),
          delivery: "steer",
        }),
        getMessageThread: async (id: string) => ({ message: { id, deliveries: [] } }),
      }) as unknown as DispatchClient,
    reply: async (_target, result) => {
      told.push(result)
    },
    taken: async () => {
      throw new Error("recorded turns must not write legacy takes")
    },
    refreshSettings: () => undefined,
    effortPicked: () => undefined,
    warn: () => undefined,
    lateRowMs: options.lateRowMs ?? 50,
  })
  const delivery = createClaudeRecordDelivery({
    identity: new SessionIdentity(sessionId, "/tmp"),
    runtime: () => runtime,
    notifier: terminalNotifier(session),
    router: () => router,
    reply: async (_target, result) => {
      told.push(result)
    },
    unreadPersonMessages: async () => writer.unread(),
    stderr: () => undefined,
  })
  const bodies = new Map<string, string>()
  return {
    asked,
    appends: () => appends,
    told,
    delivery,
    writer,
    runtime,
    /** Brings a person's message from the relay, and says whether it was answered `done`. */
    send(messageId: string, words = WORDS) {
      bodies.set(messageId, words)
      const raw = personSendFrame({
        session: sessionId,
        eventId: `event-${messageId}`,
        messageId,
        body: words,
      })
      const state = { done: false, failed: false }
      const settledSend = delivery.enqueue({ subject, raw }, openDelivery).then(
        () => {
          state.done = true
        },
        () => {
          state.failed = true
        },
      )
      return { state, settled: settledSend }
    },
    async card(words: string) {
      await delivery.enqueue(
        {
          subject,
          raw: JSON.stringify({
            source: "agent",
            source_session: "sender",
            event_id: "card",
            topic: subject,
            payload_summary: words,
          }),
        },
        openDelivery,
      )
    },
    outcomes: async () => (await runtime.read()).completions.map(({ outcome }) => outcome.kind),
    /** The person's rows that the records name, by the message. */
    async named(messageId: string): Promise<string | undefined> {
      return [...(await runtime.read()).personAttributions.values()].find(
        ({ id }) => id === messageId,
      )?.uuid
    },
    /** Dispatch's Stop of the running turn, through the server's own tmux path. */
    async stop() {
      session.observe({
        kind: "hello",
        sessionId,
        claudeVersion: "2.1.311",
        interactive: true,
      })
      session.observe({ kind: "turn-start", turnId: TURN })
      const stopping = createClaudeStop({
        inboxSocket: undefined,
        stopSocket: undefined,
        tmux: {
          mod: session,
          pane: {
            verify: async () => undefined,
            async key(_, { ready, current, beforeWrite }) {
              if (!(await ready()) || !current()) return false
              beforeWrite()
              void writer.turnEnded(TURN, "aborted").then((stop) =>
                session.observe({
                  kind: "turn-complete",
                  turnId: TURN,
                  stopReason: "aborted",
                  ...(stop === undefined ? {} : { stop }),
                }),
              )
              return true
            },
          },
        },
        sessionId: () => sessionId,
        markWaiting: delivery.markWaitingPersonMessages,
        log: () => undefined,
      })
      const outcome = await stopping.stopTurn(TURN)
      if (outcome.outcome !== "stopped") throw new Error(JSON.stringify(outcome))
      const { withdrawn } = outcome
      return { withdrawn, named: await delivery.savedWithdrawals(withdrawn) }
    },
    end: () => runtime.close(),
  }
}

/** Stops the process at one point of the note's write: nothing after that point happens. */
function endsAt(
  point: "before the write" | "before its UUID is saved" | "after its UUID is saved",
): ProcessOptions & { readonly reached: Promise<void> } {
  const { promise: reached, resolve: reach } = Promise.withResolvers<void>()
  const stopped = (): Promise<never> => {
    reach()
    return never()
  }
  if (point !== "after its UUID is saved") {
    return {
      reached,
      async append(store) {
        if (point === "before its UUID is saved") await store()
        return await stopped()
      },
    }
  }
  return {
    reached,
    attribute: (host) => async (row) => {
      const answer = await host(row)
      return row.phase === "after-write" ? await stopped() : answer
    },
  }
}

test("a message to a busy terminal is saved before its row, named by its row's UUID after it, and done once", async () => {
  const at = await conversation()
  const beforeWrite: (string | undefined)[] = []
  const running = busyProcess(at, {
    async append(store) {
      beforeWrite.push(await running.named(FIRST))
      return await store()
    },
  })
  const sent = running.send(FIRST)
  await until("the message to be done", () => sent.state.done)
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(1)
  expect(beforeWrite).toEqual([expect.any(String)])
  expect(beforeWrite).not.toEqual([rows[0]?.uuid])
  expect(await running.named(FIRST)).toBe(rows[0]?.uuid)
  expect(await running.outcomes()).toEqual(["conversation"])
  expect(running.asked.map(({ phase }) => phase)).toEqual(["before-write", "after-write"])
})

test.each([
  ["before the write", 0],
  ["before its UUID is saved", 1],
  ["after its UUID is saved", 1],
] as const)("a process that ends %s shows the message once in all", async (point, written) => {
  const at = await conversation()
  const cut = endsAt(point)
  const first = busyProcess(at, cut)
  first.send(FIRST)
  await cut.reached
  expect(await at.showing(WORDS)).toHaveLength(written)
  await first.end()

  const second = busyProcess(at)
  const again = second.send(FIRST)
  await until("the message to be done after the restart", () => again.state.done)
  expect(await at.showing(WORDS)).toHaveLength(1)
  expect(await second.outcomes()).toEqual(["conversation"])
  await second.end()

  const third = busyProcess(at)
  await third.send(FIRST).settled
  expect(await at.showing(WORDS)).toHaveLength(1)
})

test("of two equal messages, a row whose UUID was not saved goes to the one that wrote it", async () => {
  const at = await conversation()
  const cut = endsAt("before its UUID is saved")
  const first = busyProcess(at, cut)
  first.send(FIRST)
  first.send(SECOND)
  await cut.reached
  expect(await at.showing(WORDS)).toHaveLength(1)
  await first.end()

  const second = busyProcess(at)
  await Promise.all([second.send(SECOND).settled, second.send(FIRST).settled])
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(2)
  expect(rows.map(({ message }) => readCardMark(claudeRowText(message.content)))).toEqual([
    undefined,
    expect.any(String),
  ])
  expect(await second.named(FIRST)).toBe(rows[0]?.uuid)
  expect(await second.outcomes()).toEqual(["conversation", "conversation"])
})

test("a message that was never written does not take the row of a later equal one", async () => {
  const at = await conversation()
  const unwritten = endsAt("before the write")
  const first = busyProcess(at, unwritten)
  first.send(FIRST)
  await unwritten.reached
  await first.end()

  const unsaved = endsAt("before its UUID is saved")
  const second = busyProcess(at, unsaved)
  second.send(SECOND)
  await unsaved.reached
  expect(await at.showing(WORDS)).toHaveLength(1)
  await second.end()

  const third = busyProcess(at)
  const both = [third.send(FIRST), third.send(SECOND)]
  await Promise.all(both.map((sent) => sent.settled))
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(2)
  expect(await third.named(SECOND)).toBe(rows[0]?.uuid)
  expect(await third.outcomes()).toEqual(["conversation", "conversation"])
})

test("a Stop before the write takes the message back, also after a restart", async () => {
  const at = await conversation()
  const saved = Promise.withResolvers<void>()
  const first = busyProcess(at, {
    attribute: (host) => async (row) => {
      await host(row)
      saved.resolve()
      return await never()
    },
  })
  const sent = first.send(FIRST)
  await saved.promise
  expect(await first.stop()).toEqual({ withdrawn: [FIRST], named: [FIRST] })
  await sent.settled
  expect(sent.state.done).toBe(true)
  expect(first.told).toEqual([])
  expect(await first.outcomes()).toEqual(["withdrawn"])
  await first.end()

  const second = busyProcess(at)
  await second.send(FIRST).settled
  expect(await at.showing(WORDS)).toHaveLength(0)
})

test("a Stop while the store cannot save the message never writes it, and its person hears that the outcome is not known", async () => {
  const at = await conversation()
  let down = false
  const running = busyProcess(at, {
    attribute: (host) => (row) => {
      down = true
      return host(row)
    },
    records: (records) => ({
      append: async (address, batch) =>
        down ? { kind: "unavailable", reason: "down" } : await records.append(address, batch),
      recordPersonAttempt: async (identity, words) =>
        down
          ? { kind: "unavailable", reason: "down" }
          : await records.recordPersonAttempt(identity, words),
    }),
  })
  const sent = running.send(FIRST)
  await until("the save before the write to be asked", () => running.asked.length > 0)
  expect(await running.stop()).toEqual({ withdrawn: [FIRST], named: [] })
  await until("the person to be told", () => running.told.length > 0)
  expect(running.told).toEqual([{ error: expect.stringContaining("not known") }])
  expect(sent.state.done).toBe(false)
  down = false
  await sent.settled
  expect(sent.state.done).toBe(true)
  expect((await running.outcomes()).at(-1)).toBe("stop-not-known")
  expect(await at.showing(WORDS)).toHaveLength(0)
  expect(running.appends()).toBe(0)
})

test("a Stop after the write names the message, and its one row stays handled", async () => {
  const at = await conversation()
  const saving = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const running = busyProcess(at, {
    attribute: (host) => async (row) => {
      if (row.phase === "after-write") {
        saving.resolve()
        await release.promise
      }
      return await host(row)
    },
  })
  const sent = running.send(FIRST)
  await saving.promise
  const stopping = running.stop()
  await until("the withdrawal note", () => running.appends() === 2)
  release.resolve()
  expect((await stopping).withdrawn).toEqual([FIRST])
  await sent.settled
  expect(sent.state.done).toBe(true)
  expect(await running.outcomes()).toEqual(["conversation"])
  await running.end()

  const second = busyProcess(at)
  await second.send(FIRST).settled
  expect(second.appends()).toBe(0)
})

test.each(["before-write", "after-write"] as const)(
  "a store that does not answer the save %s holds the message, and its row is written once",
  async (phase) => {
    const at = await conversation()
    let down = false
    let refused = 0
    const outage = async <T>(call: () => Promise<T>) => {
      if (!down) return await call()
      refused += 1
      return { kind: "unavailable" as const, reason: "down" }
    }
    const running = busyProcess(at, {
      attribute: (host) => (row) => {
        if (row.phase === phase) down = true
        return host(row)
      },
      records: (records) => ({
        append: (address, batch) => outage(() => records.append(address, batch)),
        findRow: (address, identity) => outage(() => records.findRow(address, identity)),
        recordPersonAttempt: (identity, words) =>
          outage(() => records.recordPersonAttempt(identity, words)),
        recordPersonAttribution: (identity, uuid, words) =>
          outage(() => records.recordPersonAttribution(identity, uuid, words)),
      }),
      showMs: 50,
    })
    const sent = running.send(FIRST)
    await until("the store to refuse many saves", () => refused > 100)
    const written = phase === "before-write" ? 0 : 1
    expect(await at.showing(WORDS)).toHaveLength(written)
    expect(sent.state.done).toBe(false)
    down = false
    await sent.settled
    expect(sent.state.done).toBe(true)
    expect(running.appends()).toBe(1)
    expect(await at.showing(WORDS)).toHaveLength(1)
    expect(await running.outcomes()).toEqual(["conversation"])
  },
)

test("an append that fails after Claude Code stored its row is not written again in the same process", async () => {
  const at = await conversation()
  let storeLate: (() => Promise<string>) | undefined
  // A message that comes again is looked for twice on its way, so the row comes only after more looks than that.
  let missed = 0
  const running = busyProcess(at, {
    async append(store) {
      storeLate = store
      throw new Error("the session is shutting down")
    },
    records: (records) => ({
      async findRow(address, identity) {
        const found = await records.findRow(address, identity)
        if (storeLate !== undefined && ++missed === 4) {
          await storeLate()
          storeLate = undefined
        }
        return found
      },
    }),
    lateRowMs: 10_000,
  })
  const sent = running.send(FIRST)
  await sent.settled
  if (sent.state.failed) await running.send(FIRST).settled
  await settled()
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(1)
  expect(running.appends()).toBe(1)
  expect(await running.named(FIRST)).toBe(rows[0]?.uuid)
  expect(await running.outcomes()).toEqual(["conversation"])
})

test("an append that fails with no row shows the message once when it comes again", async () => {
  const at = await conversation()
  let failing = true
  const running = busyProcess(at, {
    async append(store) {
      if (failing) {
        failing = false
        throw new Error("the session is busy with something else")
      }
      return await store()
    },
  })
  const sent = running.send(FIRST)
  await sent.settled
  expect(sent.state.failed).toBe(true)
  expect(await at.showing(WORDS)).toHaveLength(0)
  await running.send(FIRST).settled
  expect(await at.showing(WORDS)).toHaveLength(1)
  expect(await running.outcomes()).toEqual(["conversation"])
})

test("an append that never answers is settled by its row", async () => {
  const at = await conversation()
  const running = busyProcess(at, {
    async append(store) {
      await store()
      return await never()
    },
    showMs: 50,
  })
  const sent = running.send(FIRST)
  await until("the message to be done", () => sent.state.done)
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(1)
  expect(await running.named(FIRST)).toBe(rows[0]?.uuid)
  expect(await running.outcomes()).toEqual(["conversation"])
})

test("a card to a busy terminal is found by its mark, with no save around its write", async () => {
  const at = await conversation()
  const running = busyProcess(at)
  await running.card("the migration is approved")
  expect(await at.showing("the migration is approved")).toHaveLength(1)
  expect(running.asked).toEqual([])
  expect(await running.outcomes()).toEqual(["conversation"])
})

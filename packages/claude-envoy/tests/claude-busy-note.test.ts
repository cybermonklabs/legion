import { afterEach, expect, test } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import type { DeliveryReplyArgs } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { readCardMarks } from "@legion/envoy-client/host/card-correlation"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import type { RecordView } from "@legion/envoy-client/host/records"
import { CLAUDE_STOP_NOT_KNOWN } from "@legion/pi-shared/stop-told"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until, settled as waitSettled } from "@legion/test-fixtures/wait"
import type { PromptSubmitArgs } from "claude-code"
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_NOTED_ROW_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_ROUTE_ROW_ATTRIBUTION,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallArguments,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  personRow,
} from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { type ClaudeHostRecords, createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordDelivery,
  createClaudeRecordRuntime,
  recordClaudeGap,
} from "../src/claude-record-delivery"
import { personIdentity, takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeRowText } from "../src/claude-rows"
import { createClaudeStop } from "../src/claude-stop"
import { terminalNotifier } from "../src/envoy-channel-server"
import { type ModLink, ModRequestLateError, ModRequestUnansweredError } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { createUserTurnRouter } from "../src/user-turn-router"
import { userTurnState, userTurnStateFile } from "../src/user-turn-state"
import { openDelivery, settled } from "./channel-session-harness"
import { type StoredVersion, storedRow } from "./claude-stored-rows"
import { personSendFrame } from "./dispatch-frames"
import { NO_TRANSCRIPT } from "./no-transcript"
import {
  A_MINUTE_MS,
  A_SECOND_MS,
  heldClock,
  holdsRequest,
  isAnswerLimit,
  startMod,
  untilItComes,
} from "./started-mod"

type SubmitResult = Awaited<ReturnType<WriterHost["submit"]>>

const temp = temporaryDirectories("busy-note-")
const sessionId = "33333333-3333-4333-8333-333333333333"
const binding = { sessionId, journalId: sessionId }
const subject = `notifications.agent.${sessionId}`
const TURN = "busy"
const FIRST = "44444444-4444-4444-8444-444444444444"
const SECOND = "55555555-5555-4555-8555-555555555555"
const WORDS = "ship the release   \n\n\tthen tell me when it is out  \n"
const ACCEPTED_AT = "2026-12-28T00:00:00Z"

const OWN = { kind: "plugin", name: MOD_PLUGIN_NAME, asUser: true } as const

const STORED: Readonly<Record<string, StoredVersion>> = {
  [MOD_NOTED_ROW_CLAUDE_VERSION]: "2.1.332",
  [MOD_TURN_PROMPT_CLAUDE_VERSION]: "2.1.358",
}

const runtimes = new Set<ClaudeRecordRuntime>()
const requests = new Set<ReturnType<typeof setInterval>>()
afterEach(async () => {
  for (const timer of requests) clearInterval(timer)
  requests.clear()
  await Promise.all(Array.from(runtimes, (runtime) => runtime.close()))
  runtimes.clear()
})

interface StoredRow {
  readonly uuid: string
  readonly text: string
}

interface Conversation {
  readonly configDir: string
  readonly transcriptPath: string
  readonly accepted: Map<string, string>
  showing(words: string): Promise<readonly StoredRow[]>
  add(row: Readonly<Record<string, unknown>>): Promise<void>
  takeBack(uuid: string): void
  stands(uuid: string): Promise<boolean>
}

async function conversation(): Promise<Conversation> {
  const configDir = temp()
  const transcriptPath = join(configDir, `${sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  const takenBack = new Set<string>()
  const standing = async (): Promise<readonly string[]> =>
    (await readFile(transcriptPath, "utf8"))
      .split("\n")
      .flatMap((line) => (line === "" ? [] : [(JSON.parse(line) as StoredRow).uuid]))
      .filter((uuid) => !takenBack.has(uuid))
  return {
    configDir,
    transcriptPath,
    accepted: new Map(),
    async add(row) {
      const parentUuid = (await standing()).at(-1) ?? null
      await appendFile(transcriptPath, `${JSON.stringify({ ...row, parentUuid })}\n`)
    },
    takeBack: (uuid) => void takenBack.add(uuid),
    stands: async (uuid) => (await standing()).includes(uuid),
    async showing(words) {
      const said = words.trim().split("\n")[0]?.trim() ?? ""
      return (await readFile(transcriptPath, "utf8"))
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => {
          const { attachment, message, uuid } = JSON.parse(line)
          return {
            uuid,
            text: claudeRowText(message?.content ?? attachment.content ?? attachment.prompt),
          }
        })
        .filter(({ text }) => text.includes(said))
    },
  }
}

type Attribute = (row: ModRowAttribution) => Promise<ModRowAttributionAnswer>
interface WaitingPrompt {
  readonly text: string
  enter(): Promise<void>
  drop(): void
}
interface ProcessOptions {
  readonly claudeVersion?: string
  readonly attribute?: (host: Attribute) => Attribute
  readonly records?: (records: ClaudeHostRecords) => Partial<ClaudeHostRecords>
  readonly append?: (store: () => Promise<string>) => Promise<string>
  readonly showMs?: number
  readonly holdsRequests?: true
  readonly isIdle?: true
  readonly isOutsideTmux?: true
  readonly lateRowMs?: number
  readonly link?: Pick<ModLink, "connected" | "request">
  readonly now?: () => number
  readonly opened?: RecordView
}

const never = (): Promise<never> => new Promise(() => undefined)

const REPLACED = "The plugin wrote this line in place of a message."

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
    ...(options.now === undefined ? {} : { now: options.now }),
    ...(options.opened === undefined ? {} : { opened: options.opened }),
  })
  runtimes.add(runtime)
  const claudeVersion = options.claudeVersion ?? MOD_MIN_CLAUDE_VERSION
  let appends = 0
  const prompts: WaitingPrompt[] = []
  const sleeping: (() => void)[] = []
  const limits = new Set<() => Promise<void>>()
  const engine: WriterHost = {
    async append({ message }) {
      appends += 1
      const store = async (): Promise<string> => {
        const uuid = crypto.randomUUID()
        const row = storedRow(STORED[claudeVersion] ?? "2.1.311", "card", {
          sessionId,
          uuid,
          text: claudeRowText(message.content),
        })
        await at.add(row)
        return uuid
      }
      const uuid = await (options.append?.(store) ?? store())
      return { uuid, message: { ...message, isMeta: true, role: "user" } }
    },
    async submit({ asUser, text, wait }) {
      if (wait !== false) {
        return options.isIdle === true ? await enter(text, "prompt", asUser) : { text }
      }
      const { promise, resolve } = Promise.withResolvers<SubmitResult>()
      prompts.push({
        text,
        drop: () => resolve({ drop: "the prompt was removed from the queue before it ran" }),
        enter: async () => resolve(await enter(text, "delivery")),
      })
      return await promise
    },
    rowStands: (uuid) => at.stands(uuid),
    placeOf: async (uuid) => {
      if (!(await at.stands(uuid))) return "gone"
      return answered.includes(uuid) ? "above" : "below"
    },
    storeGet: async () => undefined,
    storeSet: async () => undefined,
    storeDelete: async () => undefined,
    storeKeys: async () => [],
  }
  const enter = async (
    text: string,
    door: "delivery" | "prompt",
    asUser?: true,
  ): Promise<SubmitResult> => {
    const uuid = crypto.randomUUID()
    const claim = writer.claimRow([{ type: "text", text }])
    if (claim === undefined) throw new Error("the plugin awaits no row with these words")
    const token = claim.name?.token
    const isSaved =
      token === undefined ||
      (await ask({ token, uuid, door, submitted: true, phase: "before-next" })).saved
    if (!isSaved) writer.rowRefused(claim, "unsaved")
    const said = isSaved ? text : REPLACED
    const row = { sessionId, uuid, text: said }
    const started = { type: "user", sessionId, uuid, origin: OWN }
    if (door === "delivery") await at.add(storedRow("2.1.358", "post", row))
    else if (asUser !== true) await at.add(storedRow("2.1.358", "prompt", row))
    else await at.add({ ...started, message: { role: "user", content: said } })
    if (isSaved) writer.rowStored(claim, uuid)
    known.push(uuid)
    session.observe({
      kind: "append",
      at: Date.now(),
      uuid,
      door,
      origin: OWN,
      message: { type: "user", role: "user", content: [{ type: "text", text: said }] },
      ...(isSaved ? claim.stamp : {}),
    })
    return { text }
  }
  const asked: ModRowAttribution[] = []
  const known: string[] = []
  let answered: readonly string[] = []
  const read: string[] = []
  const host: Attribute = (row) => session.attributeRow(row)
  const attribute = options.attribute?.(host) ?? host
  const ask: Attribute = (row) => {
    asked.push(row)
    return attribute(row)
  }
  const writer = createMessageWriter({
    claudeVersion: () => claudeVersion,
    engine: () => engine,
    send: (event) => {
      if (event.kind === "append") known.push(event.uuid)
      if (event.kind === "rows-read") read.push(...event.uuids)
      session.observe(event)
    },
    sleep: () => new Promise((resolve) => sleeping.push(resolve)),
    sessionId: () => sessionId,
    isSessionOver: async () => false,
    attribute: ask,
  })
  if (options.isIdle !== true) writer.turnStarted(TURN)
  const session = modSession({
    link: options.link ?? {
      connected: () => true,
      async request(call, args, requestOptions) {
        switch (call) {
          case "session.recorded":
            return {} as never
          case "session.state":
            return {
              interactive: true,
              idle: false,
              turnId: TURN,
              unread: writer.unread(),
            } as never
          case "session.withdraw":
            await writer.personAppend()
            return {
              armed: writer.withdraw(args as ModCallArguments["session.withdraw"]),
            } as never
          case "session.take-back":
            return {
              end: writer.takeBack(args as ModCallArguments["session.take-back"]),
            } as never
          case "session.message":
            break
          default:
            throw new Error(`${call} is no call of this test`)
        }
        const input = args as ModCallArguments["session.message"]
        const name = input.eventId ?? input.recordName
        const answer =
          name === undefined
            ? writer.writeMessage(engine, input)
            : writer.writeOnce(engine, name, input)
        const late = Promise.withResolvers<never>()
        const reach = async (): Promise<void> => {
          if ((await requestOptions?.isStillAtWork?.()) === true) return
          late.reject(new ModRequestLateError("the mod did not answer in time"))
        }
        const timer = setTimeout(() => void reach(), requestOptions?.timeoutMs)
        limits.add(reach)
        return (await Promise.race([answer, late.promise]).finally(() => {
          clearTimeout(timer)
          limits.delete(reach)
        })) as never
      },
    },
    warn: () => undefined,
    ...(options.showMs === undefined ? {} : { showMs: options.showMs }),
  })
  const request = (): void => {
    writer.stepBegins()()
    writer.modelAnswered()
    writer.responded("answer")
    answered = [...known]
  }
  if (options.isIdle !== true) {
    request()
    if (options.holdsRequests !== true) requests.add(setInterval(request, 10))
  }
  const told: DeliveryReplyArgs[] = []
  const router = createUserTurnRouter({
    ...NO_TRANSCRIPT,
    records: runtime,
    sessionId: () => sessionId,
    state: userTurnState(join(at.configDir, "unused"), { handled: [], commands: [], rows: [] }),
    session,
    dispatch: async () =>
      ({
        acceptMessageDelivery: async (message_id: string) => {
          const body = bodies.get(message_id) ?? ""
          if (at.accepted.has(message_id)) {
            throw new DispatchServiceError("ACCEPT_ALREADY_ACCEPTED", 409, "accepted before")
          }
          at.accepted.set(message_id, body)
          return { message_id, body, delivery: "steer" }
        },
        getMessageThread: async (id: string) => ({
          message: {
            id,
            body: at.accepted.get(id) ?? "",
            deliveries: at.accepted.has(id)
              ? [{ attempt: 1, session_id: sessionId, state: "sent", accepted_at: ACCEPTED_AT }]
              : [],
          },
        }),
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
    ...(options.isOutsideTmux === true
      ? {}
      : {
          unreadPersonMessages: async (timeoutMs: number) =>
            (await session.stopState(timeoutMs)).unread,
        }),
    stderr: () => undefined,
  })
  const bodies = new Map<string, string>()
  const tracked = (what: string, work: Promise<unknown>) => {
    const state = { done: false, failed: false }
    const ended = work.then(
      () => {
        state.done = true
      },
      () => {
        state.failed = true
      },
    )
    return {
      state,
      get settled(): Promise<void> {
        return waitSettled(what, ended)
      },
    }
  }
  return {
    asked,
    known,
    read,
    prompts,
    appends: () => appends,
    pass() {
      for (const wake of sleeping.splice(0)) wake()
    },
    reachLimit() {
      for (const reach of limits) void reach()
    },
    told,
    delivery,
    session,
    writer,
    runtime,
    send(
      messageId: string,
      words = WORDS,
      sent: Partial<Parameters<typeof personSendFrame>[0]> = {},
    ) {
      bodies.set(messageId, words)
      const raw = personSendFrame({
        session: sessionId,
        eventId: `event-${messageId}`,
        messageId,
        body: words,
        ...sent,
      })
      const what = `message ${messageId} to end`
      return tracked(what, delivery.enqueue({ subject, raw }, openDelivery))
    },
    gap: () =>
      tracked(
        "the gap's notice to be recorded",
        recordClaudeGap(
          runtime,
          terminalNotifier(session),
          { kind: "retention_gap", message: "older messages may be missing" },
          "gap",
          () => undefined,
        ),
      ),
    gaps: async () => [...(await runtime.read()).gaps.keys()],
    async card(words: string, eventId = "card") {
      await delivery.enqueue(
        {
          subject,
          raw: JSON.stringify({
            source: "agent",
            source_session: "sender",
            event_id: eventId,
            topic: subject,
            payload_summary: words,
          }),
        },
        openDelivery,
      )
    },
    request,
    owed: async () => (await runtime.read()).owed.map(({ identity }) => identity.eventId),
    outcomes: async () => (await runtime.read()).completions.map(({ outcome }) => outcome.kind),
    async named(messageId: string): Promise<string | undefined> {
      return [...(await runtime.read()).personAttributions.values()].find(
        ({ id }) => id === messageId,
      )?.uuid
    },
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
              for (const prompt of prompts) prompt.drop()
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
      session.refreshStopState()
      await turn()
      const outcome = await stopping.stopTurn(TURN)
      if (outcome.outcome !== "stopped") throw new Error(JSON.stringify(outcome))
      const { withdrawn } = outcome
      return { withdrawn, named: await delivery.savedWithdrawals(withdrawn) }
    },
    end: () => runtime.close(),
  }
}

async function restarted(at: Conversation, options: ProcessOptions = {}) {
  const { configDir, transcriptPath } = at
  const left = await createClaudeHostRecords({ binding, configDir, transcriptPath }).read(binding)
  if (left.kind !== "found") throw new Error("the ended process left no records")
  return busyProcess(at, { ...options, opened: left.value })
}

const saysRepeat = ({ text }: Pick<StoredRow, "text">): boolean => text.includes(MAY_BE_A_REPEAT)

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
  ["before the write", 0, true],
  ["before its UUID is saved", 1, false],
  ["after its UUID is saved", 1, false],
] as const)(
  "a process that ends %s shows the message once in all, and the next one says where it may be a repeat",
  async (point, written, isRepeat) => {
    const at = await conversation()
    const cut = endsAt(point)
    const first = busyProcess(at, cut)
    first.send(FIRST)
    await waitSettled("the process to reach its end", cut.reached)
    expect(await at.showing(WORDS)).toHaveLength(written)
    await first.end()

    const second = await restarted(at)
    const again = second.send(FIRST)
    await until("the message to be done after the restart", () => again.state.done)
    expect((await at.showing(WORDS)).map(saysRepeat)).toEqual([isRepeat])
    expect(await second.outcomes()).toEqual(["conversation"])
    await second.end()

    const third = await restarted(at)
    await third.send(FIRST).settled
    expect(await at.showing(WORDS)).toHaveLength(1)
  },
)

test("of two equal messages, a row whose UUID was not saved goes to the one that wrote it", async () => {
  const at = await conversation()
  const cut = endsAt("before its UUID is saved")
  const first = busyProcess(at, cut)
  first.send(FIRST)
  first.send(SECOND)
  await waitSettled("the process to reach its end", cut.reached)
  expect(await at.showing(WORDS)).toHaveLength(1)
  await first.end()

  const second = busyProcess(at)
  await Promise.all([second.send(SECOND).settled, second.send(FIRST).settled])
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(2)
  expect(rows.map(({ text }) => readCardMarks(text))).toEqual([undefined, undefined])
  expect([await second.named(FIRST), await second.named(SECOND)]).toEqual(
    rows.map(({ uuid }) => uuid),
  )
  expect(await second.outcomes()).toEqual(["conversation", "conversation"])
})

test("a message that was never written does not take the row of a later equal one", async () => {
  const at = await conversation()
  const unwritten = endsAt("before the write")
  const first = busyProcess(at, unwritten)
  first.send(FIRST)
  await waitSettled("the process to reach its end", unwritten.reached)
  await first.end()

  const unsaved = endsAt("before its UUID is saved")
  const second = busyProcess(at, unsaved)
  second.send(SECOND)
  await waitSettled("the process to reach its end", unsaved.reached)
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
  expect((await running.outcomes()).at(-1)).toBe("stop-not-known")
  expect(running.told).toEqual([{ error: CLAUDE_STOP_NOT_KNOWN }])
  await running.end()

  const second = busyProcess(at)
  await second.send(FIRST).settled
  expect(second.appends()).toBe(0)
})

test("a Stop on a message that is written and not on disk yet tells its person that the outcome is not known", async () => {
  const at = await conversation()
  let isOnDisk = false
  const absent = { kind: "absent" } as const
  const running = busyProcess(at, {
    holdsRequests: true,
    records: ({ findNamedRow, findRow }) => ({
      findNamedRow: async (...row) => (isOnDisk ? await findNamedRow(...row) : absent),
      findRow: async (...row) => (isOnDisk ? await findRow(...row) : absent),
    }),
  })
  const sent = running.send(FIRST)
  await until("the UUID of the message's row to be saved", async () => {
    const [row] = await at.showing(WORDS)
    return row !== undefined && (await running.named(FIRST)) === row.uuid
  })
  await settled()
  expect((await running.stop()).withdrawn).toEqual([FIRST])
  await sent.settled
  expect(running.told).toEqual([{ error: CLAUDE_STOP_NOT_KNOWN }])
  expect(await running.outcomes()).toEqual(["stop-not-known"])
  isOnDisk = true
  await running.end()

  const second = busyProcess(at)
  await second.send(FIRST).settled
  expect(second.appends()).toBe(0)
})

test("a Stop whose note fails while the row's UUID is still being saved tells the person that the outcome is not known", async () => {
  const at = await conversation()
  const saving = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  let isSaved = false
  const running = busyProcess(at, {
    holdsRequests: true,
    append: async (store) => {
      if (running.appends() > 1) throw new Error("the note is not written")
      return await store()
    },
    records: (records) => ({
      findRow: async (...row) => (isSaved ? await records.findRow(...row) : { kind: "absent" }),
      recordPersonAttribution: async (...row) => {
        saving.resolve()
        await release.promise
        const answer = await records.recordPersonAttribution(...row)
        isSaved = true
        return answer
      },
    }),
  })
  running.send(FIRST)
  await saving.promise
  await expect(running.stop()).rejects.toThrow("did not append the withdrawal note")
  release.resolve()
  await until("the person to be told", () => running.told.length > 0)
  expect(running.told).toEqual([{ error: CLAUDE_STOP_NOT_KNOWN }])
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
        findRepeat: (address, identity, at) =>
          outage(() => records.findRepeat(address, identity, at)),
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
  let looksWithoutRow = 0
  const running = busyProcess(at, {
    async append(store) {
      storeLate = store
      throw new Error("the session is shutting down")
    },
    records: (records) => ({
      async findRow(address, identity) {
        const found = await records.findRow(address, identity)
        if (storeLate !== undefined && ++looksWithoutRow === 4) {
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

test("a message whose append answers only after the limit holds back no later card, and shows once", async () => {
  const at = await conversation()
  const late = Promise.withResolvers<void>()
  const running = busyProcess(at, {
    async append(store) {
      if (running.appends() === 1) await late.promise
      return await store()
    },
  })
  const sent = running.send(FIRST)
  await until("Claude Code to get the message", () => running.appends() === 1)
  running.reachLimit()
  await waitSettled("the later card to end", running.card(CARD_WORDS))
  expect(await at.showing(CARD_WORDS)).toHaveLength(1)
  expect(await at.showing(WORDS)).toEqual([])

  late.resolve()
  await sent.settled
  expect(sent.state.failed).toBe(false)
  expect((await at.showing(WORDS)).map(saysRepeat)).toEqual([false])
  expect(await running.outcomes()).toEqual(["conversation", "conversation"])
})

test("a card to a busy terminal is saved as handed over before its write, and is found by its mark", async () => {
  const at = await conversation()
  const handedOver: (string | undefined)[] = []
  const running = busyProcess(at, {
    async append(store) {
      const { handOvers } = await running.runtime.read()
      handedOver.push(...handOvers.map(({ eventId }) => eventId))
      return await store()
    },
  })
  await waitSettled("the card to end", running.card("the migration is approved"))
  expect(handedOver).toEqual(["card"])
  expect(await at.showing("the migration is approved")).toHaveLength(1)
  expect(running.asked).toEqual([])
  expect(await running.outcomes()).toEqual(["conversation"])
})

test.each([
  ["before the write", true],
  ["before its UUID is saved", false],
] as const)(
  "a card whose process ends %s shows once in all, and only a card that may be a repeat says so",
  async (point, isRepeat) => {
    const at = await conversation()
    const cut = endsAt(point)
    const first = busyProcess(at, cut)
    void first.card("the migration is approved").catch(() => undefined)
    await waitSettled("the process to reach its end", cut.reached)
    await first.end()

    const second = await restarted(at)
    await waitSettled("the card to end", second.card("the migration is approved"))
    await waitSettled("the card to end", second.card("the release is out", "later"))
    expect((await at.showing("the migration is approved")).map(saysRepeat)).toEqual([isRepeat])
    expect((await at.showing("the release is out")).map(saysRepeat)).toEqual([false])
    await second.end()

    const third = await restarted(at)
    await waitSettled("the card to end", third.card("the migration is approved"))
    expect(third.appends()).toBe(0)
  },
)

const ENTERS = { claudeVersion: MOD_TURN_PROMPT_CLAUDE_VERSION } as const

const IDLE = { ...ENTERS, isIdle: true, holdsRequests: true } as const
const CARD_WORDS = "the migration is approved"

test.each([
  ["a person's message", WORDS],
  ["an agent's message", CARD_WORDS],
] as const)(
  "%s that starts a turn is handled only by a request: an Escape before the first one makes it wait and come again",
  async (_, words) => {
    const at = await conversation()
    const running = busyProcess(at, IDLE)
    let isDone = false
    const sent = words === WORDS ? running.send(FIRST).settled : running.card(words)
    void sent.then(() => {
      isDone = true
    })
    await until("the prompt's row", () => running.known.length === 1)
    const [started = ""] = running.known
    running.writer.turnStarted(TURN)
    at.takeBack(started)
    await running.writer.turnEnded(TURN, "aborted")
    await settled()
    expect(running.read).toEqual([])
    expect(isDone).toBe(false)
    expect(await running.outcomes()).toEqual([])

    await running.writer.promptEnters()
    expect(await at.showing(words)).toHaveLength(2)
    running.writer.turnStarted("next")
    running.request()
    await waitSettled("the message to end", sent)
    expect(running.read).toEqual([started])
    expect(await running.outcomes()).toEqual(["conversation"])
  },
)

test.each([
  ["a person's message", WORDS],
  ["an agent's message", CARD_WORDS],
] as const)(
  "an Escape just after a step began leaves %s unread where its line stands, and the next request carries that line",
  async (_, words) => {
    const at = await conversation()
    const running = busyProcess(at, IDLE)
    let isDone = false
    const sent = words === WORDS ? running.send(FIRST).settled : running.card(words)
    void sent.then(() => {
      isDone = true
    })
    await until("the prompt's row", () => running.known.length === 1)
    running.writer.turnStarted(TURN)
    running.writer.stepBegins()
    await running.writer.turnEnded(TURN, "aborted")
    await settled()
    expect(running.read).toEqual([])
    expect(isDone).toBe(false)
    expect(await running.outcomes()).toEqual([])

    await running.writer.promptEnters()
    running.writer.turnStarted("next")
    running.request()
    await waitSettled("the message to end", sent)
    expect(running.read).toEqual([...running.known])
    expect(await running.outcomes()).toEqual(["conversation"])
    expect(await at.showing(words)).toHaveLength(1)
  },
)

test.each([
  ["a person's message that shows as a card stays away", WORDS, 1],
  ["an agent's card comes again", CARD_WORDS, 2],
] as const)("after a Stop of the turn that it started, %s", async (_, words, rows) => {
  const at = await conversation()
  const running = busyProcess(at, IDLE)
  if (words === WORDS) {
    const identity = personIdentity(binding, FIRST, 1, "steer")
    const tried = { identity, acceptedAt: running.runtime.now() }
    await running.runtime.append([running.runtime.record("acceptance-attempt", tried)])
    running.send(FIRST)
  } else void running.card(words).catch(() => undefined)
  await until("the prompt's row", () => running.known.length === 1)
  const [started = ""] = running.known
  running.writer.turnStarted(TURN)
  at.takeBack(started)
  await running.stop()
  await running.writer.promptEnters()
  const shown = (await at.showing(words)).map(({ text }) => text.includes("\n  mark: "))
  expect(shown).toEqual(Array.from({ length: rows }, () => true))
})

test.each(["stands", "is gone"] as const)(
  "a Stop just after a step began calls the outcome of its message not known where its line %s, and the message stays away",
  async (line) => {
    const at = await conversation()
    const running = busyProcess(at, IDLE)
    const sent = running.send(FIRST)
    await until("the prompt's row", () => running.known.length === 1)
    const [started = ""] = running.known
    running.writer.turnStarted(TURN)
    running.writer.stepBegins()
    if (line === "is gone") at.takeBack(started)
    expect(await running.stop()).toEqual({ withdrawn: [], named: [] })
    await sent.settled
    expect(running.read).toEqual([])
    expect(running.told).toEqual([{ error: CLAUDE_STOP_NOT_KNOWN }])
    expect(await running.outcomes()).toEqual(["stop-not-known"])
    await running.writer.promptEnters()
    expect(await at.showing(WORDS)).toHaveLength(1)
  },
)

test.each([
  ["a card", "an error", "stands", 1],
  ["a card", "an Escape", "stands", 1],
  ["a card", "an Escape", "is gone at once", 2],
  ["a card", "an Escape", "is gone before the next prompt", 2],
  ["a card", "an Escape", "is gone once the next prompt stands", 2],
  ["a queued prompt", "an error", "stands", 0],
  ["a queued prompt", "an Escape", "stands", 0],
  ["a queued prompt", "an Escape", "is gone at once", 1],
] as const)(
  "%s that came after a refused request, in a turn without an answer, stays open after %s where its line %s, and shows once more only where the line is gone",
  async (kind, end, line, appends) => {
    const at = await conversation()
    const running = busyProcess(at, IDLE)
    running.writer.turnStarted(TURN)
    running.writer.stepBegins()()
    let isDone = false
    const sent = kind === "a card" ? running.card(CARD_WORDS) : running.send(FIRST).settled
    void sent.then(() => {
      isDone = true
    })
    if (kind === "a queued prompt") {
      await until("the message to wait for the turn", () => running.prompts.length === 1)
      await running.prompts[0]?.enter()
    }
    await until("the message's row", () => running.known.length === 1)
    const [row = ""] = running.known
    running.writer.stepBegins()()
    if (line === "is gone at once") at.takeBack(row)
    await running.writer.turnEnded(TURN, end === "an error" ? "error" : "aborted")
    running.writer.pointAtTurnEnd(TURN)
    await settled()
    expect(running.read).toEqual([])
    expect(isDone).toBe(false)

    if (line === "is gone before the next prompt") at.takeBack(row)
    await running.writer.promptEnters()
    if (line === "is gone once the next prompt stands") at.takeBack(row)
    running.writer.turnStarted("next")
    await until("a request that carries the message", () => {
      running.request()
      return isDone
    })
    expect(running.read).toEqual([row])
    expect(running.appends()).toBe(appends)
    expect(await running.outcomes()).toEqual(["conversation"])
  },
)

test("a card that is written again under the next prompt stays open until the model answers there, and shows once more where an Escape takes that line too", async () => {
  const at = await conversation()
  const running = busyProcess(at, IDLE)
  running.writer.turnStarted(TURN)
  running.writer.stepBegins()()
  let isDone = false
  void running.card(CARD_WORDS).then(() => {
    isDone = true
  })
  await until("the card's line", () => running.known.length === 1)
  const [first = ""] = running.known
  await running.writer.turnEnded(TURN, "aborted")
  await running.writer.promptEnters()
  at.takeBack(first)

  running.writer.turnStarted("next")
  running.writer.stepBegins()()
  await until("the line under the next prompt", () => running.known.length === 2)
  const [, second = ""] = running.known
  running.writer.stepBegins()()
  at.takeBack(second)
  await running.writer.turnEnded("next", "aborted")
  await settled()
  expect(running.read).toEqual([])
  expect(isDone).toBe(false)

  await running.writer.promptEnters()
  running.writer.turnStarted("last")
  await until("a request that carries the card", () => {
    running.request()
    return isDone
  })
  expect(running.read).toEqual([first])
  expect(running.appends()).toBe(3)
  expect(await running.outcomes()).toEqual(["conversation"])
})

test("a Stop after a request without an answer calls the outcome of a message that came during its turn not known", async () => {
  const running = busyProcess(await conversation(), IDLE)
  running.writer.turnStarted(TURN)
  const sent = running.send(FIRST)
  await until("the message to wait for the turn", () => running.prompts.length === 1)
  await running.prompts[0]?.enter()
  running.writer.stepBegins()()
  expect(await running.stop()).toEqual({ withdrawn: [], named: [] })
  await sent.settled
  expect(running.read).toEqual([])
  expect(running.told).toEqual([{ error: CLAUDE_STOP_NOT_KNOWN }])
  expect(await running.outcomes()).toEqual(["stop-not-known"])
  await running.writer.promptEnters()
  expect(running.appends()).toBe(0)
})

test("a gap's notice that waits at an Escape is recorded only once a request carries it", async () => {
  const at = await conversation()
  const running = busyProcess(at, { holdsRequests: true })
  const gap = running.gap()
  await until("the notice's row", () => running.known.length === 1)
  running.writer.responded("answer")
  await running.writer.turnEnded(TURN, "aborted")
  expect(running.read).toEqual([])
  expect(await running.gaps()).toEqual([])

  running.writer.turnStarted("next")
  running.request()
  await gap.settled
  expect(gap.state.done).toBe(true)
  expect(await running.gaps()).toEqual(["gap"])
  expect(running.appends()).toBe(1)
})

test.each([
  "<bash-input>ls</bash-input> is what I typed",
  "<local-command-stdout>no output</local-command-stdout> is what I saw",
  "<command-name>/config</command-name> does nothing here",
])("a message that begins with %s is done by its row, also after a restart", async (words) => {
  const at = await conversation()
  const first = busyProcess(at, IDLE)
  const sent = first.send(FIRST, words)
  await until("the prompt's row", () => first.known.length === 1)
  first.writer.turnStarted(TURN)
  first.request()
  const later = first.card(CARD_WORDS)
  await until("the later card's row", () => first.known.length === 2)
  first.request()
  await waitSettled("the later card to end", later)
  expect(sent.state.done).toBe(true)
  await first.end()

  const second = busyProcess(at, IDLE)
  await second.send(FIRST, words).settled
  expect(await at.showing(words)).toHaveLength(1)
  expect(await second.outcomes()).toEqual(["conversation", "conversation"])
})

test("a message that waited when a release without records ended shows once after the upgrade, as the person's own words", async () => {
  const at = await conversation()
  at.accepted.set(FIRST, WORDS)
  const stateDirectory = temp()
  const turns = userTurnStateFile(stateDirectory, sessionId)
  const attempt = `${FIRST}#1`
  await mkdir(dirname(turns), { recursive: true })
  await writeFile(
    turns,
    JSON.stringify({
      handled: [attempt],
      commands: [],
      rows: [],
      waiting: [{ attempt, message_id: FIRST, body: WORDS, mode: "steer" }],
    }),
  )
  const { configDir, transcriptPath } = at
  const records = createClaudeHostRecords({ binding, configDir, transcriptPath })
  expect((await takeOverClaudeRecords({ binding, records, stateDirectory })).kind).toBe("found")

  const running = busyProcess(at, ENTERS)
  const sent = running.send(FIRST)
  await until("the message to wait for the turn", () => running.prompts.length === 1)
  expect(running.prompts[0]?.text).toBe(WORDS)
  await running.prompts[0]?.enter()
  await sent.settled
  expect(await at.showing(WORDS)).toHaveLength(1)
  await running.send(FIRST).settled
  expect(running.prompts).toHaveLength(1)
})

test("a message that waits for the running turn is not handled before its row, and holds back no later card", async () => {
  const at = await conversation()
  const running = busyProcess(at, ENTERS)
  const sent = running.send(FIRST)
  await until("the message to wait for the turn", () => running.prompts.length === 1)
  expect(running.prompts[0]?.text).toBe(WORDS)
  await waitSettled("the card to end", running.card("the migration is approved"))
  await settled()
  expect(sent.state).toEqual({ done: false, failed: false })
  expect(await running.outcomes()).toEqual(["conversation"])
  expect(await running.named(FIRST)).toBeUndefined()

  await running.prompts[0]?.enter()
  await sent.settled
  expect(sent.state.done).toBe(true)
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(1)
  expect(await running.named(FIRST)).toBe(rows[0]?.uuid)
  expect(running.asked.map(({ phase }) => phase)).toEqual(["before-next"])
  expect(await running.outcomes()).toEqual(["conversation", "conversation"])
})

test("a retry in the other mode that shows as a card while the first send waits for the running turn is handled by the card's row, and the first send by its own", async () => {
  const at = await conversation()
  const running = busyProcess(at, ENTERS)
  const completed = async () =>
    (await running.runtime.read()).completions.map(({ identity }) => identity.person?.attempt)
  const first = running.send(FIRST, WORDS, { mode: "aside" })
  await until("the message to wait for the turn", () => running.prompts.length === 1)
  const retry = running.send(FIRST, WORDS, { eventId: "retry", attempt: 2, mode: "steer" })
  await retry.settled
  expect(retry.state.done).toBe(true)
  expect(first.state).toEqual({ done: false, failed: false })
  expect(await completed()).toEqual([2])
  const [card] = await at.showing(WORDS)
  expect(card?.text).toContain("\n  mark: ")

  await running.prompts[0]?.enter()
  await first.settled
  expect(first.state.done).toBe(true)
  expect(await completed()).toEqual([2, 1])
  expect(await running.outcomes()).toEqual(["conversation", "conversation"])
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(2)
  expect(rows[0]).toEqual(card)
  expect(await running.named(FIRST)).toBe(rows[1]?.uuid)
})

test("a process that ends while the message waits shows it once after the restart, as the person's own words", async () => {
  const at = await conversation()
  const first = busyProcess(at, ENTERS)
  first.send(FIRST)
  await until("the message to wait for the turn", () => first.prompts.length === 1)
  await first.end()
  expect(await at.showing(WORDS)).toEqual([])

  const second = await restarted(at, ENTERS)
  const again = second.send(FIRST)
  await until("the message to wait again", () => second.prompts.length === 1)
  expect(second.prompts[0]?.text).toBe(WORDS)
  await second.prompts[0]?.enter()
  await again.settled
  expect(again.state.done).toBe(true)
  expect(await at.showing(WORDS)).toHaveLength(1)
  expect(await second.outcomes()).toEqual(["conversation"])
  await second.end()

  const third = await restarted(at, ENTERS)
  await third.send(FIRST).settled
  expect(third.prompts).toEqual([])
  expect(await at.showing(WORDS)).toHaveLength(1)
})

test("a process that ends between an entered message's row and its record does not show it again", async () => {
  const at = await conversation()
  const first = busyProcess(at, {
    ...ENTERS,
    records: (records) => ({
      append: async (address, batch) =>
        batch.some(({ kind }) => kind === "completion")
          ? { kind: "unavailable", reason: "the process ends before this record" }
          : await records.append(address, batch),
    }),
  })
  first.send(FIRST)
  await until("the message to wait for the turn", () => first.prompts.length === 1)
  await first.prompts[0]?.enter()
  expect(await at.showing(WORDS)).toHaveLength(1)

  const second = busyProcess(at, ENTERS)
  const again = second.send(FIRST)
  await again.settled
  expect(again.state.done).toBe(true)
  expect(second.prompts).toEqual([])
  expect(await second.outcomes()).toEqual(["conversation"])
  expect(await at.showing(WORDS)).toHaveLength(1)
})

test("a process that ends once the UUID is saved, but not the row, still shows the message as the person's own words, and says that it may be a repeat", async () => {
  const at = await conversation()
  const cut = Promise.withResolvers<void>()
  const first = busyProcess(at, {
    ...ENTERS,
    attribute: (host) => async (row) => {
      await host(row)
      cut.resolve()
      return await never()
    },
  })
  first.send(FIRST)
  await until("the message to wait for the turn", () => first.prompts.length === 1)
  void first.prompts[0]?.enter()
  await cut.promise
  await first.end()

  const second = await restarted(at, ENTERS)
  const again = second.send(FIRST)
  await until("the message to wait again", () => second.prompts.length === 1)
  expect(second.prompts[0]?.text).toBe(`${WORDS}\n${MAY_BE_A_REPEAT}`)
  await second.prompts[0]?.enter()
  await again.settled
  const rows = await at.showing(WORDS)
  expect(rows).toHaveLength(1)
  expect(await second.named(FIRST)).toBe(rows[0]?.uuid)
  expect(await second.outcomes()).toEqual(["conversation"])
  await second.end()

  const third = await restarted(at, ENTERS)
  await third.send(FIRST).settled
  expect(third.prompts).toEqual([])
})

test("a Stop takes back a message that waits for the turn, also after a restart", async () => {
  const at = await conversation()
  const first = busyProcess(at, ENTERS)
  const sent = first.send(FIRST)
  await until("the message to wait for the turn", () => first.prompts.length === 1)
  expect(await first.stop()).toEqual({ withdrawn: [FIRST], named: [FIRST] })
  await sent.settled
  expect(sent.state.done).toBe(true)
  expect(first.told).toEqual([])
  expect(await first.outcomes()).toEqual(["withdrawn"])
  await first.end()

  const second = busyProcess(at, ENTERS)
  await second.send(FIRST).settled
  expect(second.prompts).toEqual([])
  expect(await at.showing(WORDS)).toEqual([])
})

test("a waiting message that an Escape drops becomes one row that names the user, and is handled by that row", async () => {
  const at = await conversation()
  const running = busyProcess(at, ENTERS)
  const sent = running.send(FIRST)
  await until("the message to wait for the turn", () => running.prompts.length === 1)
  running.prompts[0]?.drop()
  expect(await running.writer.turnEnded(TURN, "aborted")).toBeUndefined()
  running.writer.pointAtTurnEnd(TURN)
  await sent.settled
  expect(sent.state.done).toBe(true)
  const rows = await at.showing(WORDS)
  expect(rows.map(({ text }) => text)).toEqual([personRow(WORDS)])
  expect(await running.named(FIRST)).toBe(rows[0]?.uuid)
  expect(await running.outcomes()).toEqual(["conversation"])
  await running.end()

  const second = busyProcess(at, ENTERS)
  await second.send(FIRST).settled
  expect(await at.showing(WORDS)).toHaveLength(1)
})

test("an entered message whose UUID the store cannot save becomes a row once the store answers", async () => {
  const at = await conversation()
  let refuses = true
  const running = busyProcess(at, {
    ...ENTERS,
    attribute: (host) => async (row) => (refuses ? { saved: false } : await host(row)),
  })
  const sent = running.send(FIRST)
  await until("the message to wait for the turn", () => running.prompts.length === 1)
  await running.prompts[0]?.enter()
  await settled()
  expect(await at.showing(WORDS)).toEqual([])
  refuses = false
  running.pass()
  await sent.settled
  expect(sent.state.done).toBe(true)
  expect(await at.showing(WORDS)).toHaveLength(1)
  expect(await running.outcomes()).toEqual(["conversation"])
})

const RECONNECT_MS = 1_000
const A_LONG_WAIT_MS = 90_000

async function overARestart(terminal: Pick<ProcessOptions, "isOutsideTmux"> = {}) {
  const { clock, passes } = heldClock()
  const at = await conversation()
  const waiting: { readonly args: PromptSubmitArgs; readonly answer: (text: string) => void }[] = []
  let notes = 0
  let taken = 0
  const mod = await startMod({
    clock,
    async append({ message }) {
      notes += 1
      const uuid = crypto.randomUUID()
      const text = claudeRowText(message.content)
      await at.add(storedRow("2.1.358", "card", { sessionId, uuid, text }))
      return { uuid, message: { ...message, isMeta: true, role: "user" } }
    },
    submit: (args) => {
      const { promise, resolve } = Promise.withResolvers<SubmitResult>()
      waiting.push({ args, answer: (text) => resolve({ text }) })
      return promise
    },
    observe: (event) => server.session.observe(event),
    attribute: (row) => server.session.attributeRow(row),
  })
  let link = mod.server
  const options: ProcessOptions = {
    ...ENTERS,
    ...terminal,
    holdsRequests: true,
    link: {
      connected: () => link.connected(),
      request: (...call) => {
        const answer = link.request(...call)
        const counts = (): void => {
          if (call[0] === "session.message") taken += 1
        }
        void answer.then(counts, () => undefined)
        return answer
      },
    },
  }
  let server: ReturnType<typeof busyProcess> = busyProcess(at, options)
  await mod.run("session.start", { cwd: mod.directory, isInteractive: true })
  await until("the mod's first poll", () => link.connected())
  await mod.run("turn.start", { text: "go", turnId: TURN })
  await mod.request(TURN)
  server.send(FIRST)
  await until("the message to wait for the turn", () => waiting.length === 1 && taken === 1)
  return {
    at,
    mod,
    passes,
    waiting,
    server: () => server,
    isLinked: () => link.connected(),
    writes: () => notes + waiting.length,
    taken: () => taken,
    async enters(door: "delivery" | "prompt", { isAnsweredFirst = false } = {}): Promise<string> {
      const prompt = waiting.shift()
      if (prompt === undefined) throw new Error("no prompt waits")
      const { args, answer } = prompt
      if (isAnsweredFirst) answer(args.text)
      const uuid = crypto.randomUUID()
      const text = await mod.enters({ text: args.text, uuid, door })
      const row = { sessionId, uuid, text }
      if (door === "delivery") await at.add(storedRow("2.1.358", "post", row))
      else if (args.asUser !== true) await at.add(storedRow("2.1.358", "prompt", row))
      else {
        const message = { role: "user", content: text }
        await at.add({ type: "user", sessionId, uuid, origin: OWN, message })
      }
      answer(text)
      return uuid
    },
    async stops(): Promise<void> {
      await server.end()
      await link.close()
    },
    async starts(): Promise<void> {
      server = await restarted(at, options)
      link = await mod.startServer()
      await untilItComes(passes, () => link.connected())
    },
    async ends(turnId: string): Promise<void> {
      const how = { answer: "", durationMs: 1, isAborted: false, reason: "answer" }
      await mod.run("turn.complete", { ...how, turnId })
    },
  }
}

test.each(["once its turn has ended", "while the model's request is still open"] as const)(
  "a message whose line comes while the plugin's server is down, and that Envoy sends again %s, is in the next request once",
  async (when) => {
    const host = await overARestart()
    const { at, mod } = host
    await host.stops()
    const entering = host.enters("delivery")
    await host.starts()
    const line = await entering

    const answer = Promise.withResolvers<void>()
    const open = mod.request(TURN, async function* () {
      await answer.promise
      yield { kind: "text", index: 0, text: "ready" }
    })
    const ends = async (): Promise<void> => {
      answer.resolve()
      await open
      await host.ends(TURN)
    }
    if (when === "once its turn has ended") {
      await ends()
      await until("the mod to let go of the message", async () => {
        const { unread } = await host.server().session.stopState()
        return unread.length === 0
      })
    }
    host.passes(A_LONG_WAIT_MS)
    const again = host.server().send(FIRST)
    await until("the message to come again", () => host.writes() > 0)
    if (when === "while the model's request is still open") await ends()
    await until("the prompt of the next turn", () => host.waiting.length > 0)
    await host.enters("prompt")
    await mod.run("turn.start", { text: "next", turnId: "next" })
    const rows = await at.showing(WORDS)
    const inTheLine = rows.filter(({ uuid }) => uuid === line)
    expect({ copies: rows.length, inTheLine: inTheLine.length }).toEqual({
      copies: 1,
      inTheLine: 0,
    })
    await mod.request("next")
    await again.settled
    expect(again.state.done).toBe(true)
    expect(await host.server().outcomes()).toEqual(["conversation"])
  },
)

test("a message that Envoy sends again over a minute later, while the plugin still waits for its line, is handled by that line", async () => {
  const host = await overARestart()
  await host.stops()
  await host.starts()
  host.passes(A_LONG_WAIT_MS)
  const again = host.server().send(FIRST)
  await until("the mod's answer to the message that comes again", () => host.taken() === 2)
  const line = await host.enters("delivery")
  await host.mod.request(TURN)
  await again.settled
  expect(again.state.done).toBe(true)
  expect((await host.at.showing(WORDS)).map(({ uuid }) => uuid)).toEqual([line])
  expect(await host.server().named(FIRST)).toBe(line)
  expect(await host.server().outcomes()).toEqual(["conversation"])
})

test.each([
  ["once its turn has ended", {}],
  ["while its turn still runs", {}],
  ["while its turn still runs, outside tmux", { isOutsideTmux: true }],
] as const)(
  "a message whose line came while the plugin's server was away for over a minute, and that is sent again %s, is in the next request once",
  async (when, terminal) => {
    const host = await overARestart(terminal)
    const { at, mod } = host
    await host.stops()
    let hasLine = false
    void host.enters("delivery").then(() => {
      hasLine = true
    })
    await until("the mod to stop waiting for its server", () => {
      host.passes(RECONNECT_MS)
      return hasLine
    })
    host.passes(A_MINUTE_MS)
    const isOver = when === "once its turn has ended"
    if (isOver) await host.ends(TURN)
    await host.starts()

    const again = host.server().send(FIRST)
    if (!isOver) {
      await until("the message to come again", () => host.writes() > 0 || !host.isLinked())
      await host.ends(TURN)
    }
    await until("the prompt of the next turn", () => host.waiting.length > 0 || !host.isLinked())
    if (host.waiting.length > 0) await host.enters("prompt")
    await mod.run("turn.start", { text: "next", turnId: "next" })
    expect({ copies: (await at.showing(WORDS)).length }).toEqual({ copies: 1 })
    await mod.request("next")
    await again.settled
    expect(again.state.done).toBe(true)
    expect(await host.server().outcomes()).toEqual(["conversation"])
  },
)

test("a message that waited for over a minute, and whose line waits for its save as the plugin's server starts again, comes again as no card and is handled once", async () => {
  useRowGuard(30_000)
  const host = await overARestart()
  const { at, mod } = host
  host.passes(A_LONG_WAIT_MS)
  const save = holdsRequest(mod.engine, MOD_ROUTE_ROW_ATTRIBUTION, mod.server.socketPath)
  const line = host.enters("delivery", { isAnsweredFirst: true })
  await until("the line to wait for its save", save.isHeld)
  await host.stops()
  await host.starts()

  const again = host.server().send(FIRST)
  await until("the mod's answer to the message that comes again", () => host.taken() === 2)
  expect((await host.server().runtime.read()).handOvers).toEqual([])

  save.goesOn()
  await line
  await mod.request(TURN)
  await until("the message's own row", () =>
    mod.events.some((event) => event.kind === "append" && event.dispatchMessageId === FIRST),
  )
  await mod.request(TURN)
  await again.settled
  expect(again.state.done).toBe(true)
  expect(await at.showing(WORDS)).toHaveLength(1)
  expect(await host.server().outcomes()).toEqual(["conversation"])
}, 30_000)

test("a row that Claude Code heads as no user's says that the user wrote it, and is still known as the message", async () => {
  const at = await conversation()
  const running = busyProcess(at, { claudeVersion: MOD_NOTED_ROW_CLAUDE_VERSION })
  const sent = running.send(FIRST)
  await sent.settled
  expect(sent.state.done).toBe(true)
  const rows = await at.showing(WORDS)
  expect(rows.map(({ text }) => text)).toEqual([personRow(WORDS)])
  expect(await running.outcomes()).toEqual(["conversation"])
  await running.end()

  const second = busyProcess(at, { claudeVersion: MOD_NOTED_ROW_CLAUDE_VERSION })
  await second.send(FIRST).settled
  expect(second.appends()).toBe(0)
})

test.each([
  ["whose request the mod left without an answer", MOD_MIN_CLAUDE_VERSION],
  ["whose prompt an Escape dropped", MOD_TURN_PROMPT_CLAUDE_VERSION],
] as const)(
  "a message %s, and that the store cannot save for over a minute, goes back and comes again as one card",
  async (_, version) => {
    const at = await conversation()
    const isPrompt = version === MOD_TURN_PROMPT_CLAUDE_VERSION
    const clock = { at: Date.now() }
    let isSilent = true
    let refusals = 0
    let isLeft = false
    const left = Promise.withResolvers<never>()
    left.promise.catch(() => undefined)
    const answers: boolean[] = []
    const dropped = Promise.withResolvers<SubmitResult>()
    const mod = await startMod({
      version,
      async append({ message }) {
        const uuid = crypto.randomUUID()
        const text = claudeRowText(message.content)
        await at.add(storedRow(STORED[version] ?? "2.1.311", "card", { sessionId, uuid, text }))
        return { uuid, message: { ...message, isMeta: true, role: "user" } }
      },
      submit: () => dropped.promise,
      observe: (event) => running.session.observe(event),
      async attribute(row) {
        const answer = await running.session.attributeRow(row)
        answers.push(answer.saved)
        return answer
      },
    })
    const running: ReturnType<typeof busyProcess> = busyProcess(at, {
      claudeVersion: version,
      holdsRequests: true,
      now: () => clock.at,
      records: (records) => ({
        async recordPersonAttempt(...attempt) {
          if (!isSilent) return await records.recordPersonAttempt(...attempt)
          refusals += 1
          return { kind: "unavailable", reason: "the store is down" }
        },
      }),
      link: {
        connected: mod.server.connected,
        request: (...call) => {
          const answer = mod.server.request(...call)
          if (isPrompt || isLeft || call[0] !== "session.message") return answer
          isLeft = true
          answer.catch(() => undefined)
          return left.promise
        },
      },
    })
    const turnId = isPrompt ? "next" : TURN
    const carried = (isDone: () => boolean) =>
      until("a request to carry it", async () => {
        await mod.request(turnId)
        return isDone()
      })
    await mod.run("session.start", { cwd: mod.directory, isInteractive: true })
    await until("the mod's first poll", () => mod.server.connected())
    await mod.run("turn.start", { text: "go", turnId: TURN })
    await mod.request(TURN)
    const sent = running.send(FIRST)
    if (isPrompt) {
      await until("the message to wait for the turn", () => mod.submits.length === 1)
      await settled()
      dropped.resolve({ drop: "the prompt was removed from the queue before it ran" })
      const aborted = { answer: "", durationMs: 1, isAborted: true, reason: "aborted" }
      await mod.run("turn.complete", { ...aborted, turnId: TURN })
      await mod.run("turn.start", { text: "go on", turnId })
      await mod.request(turnId)
    }
    await until("the store to refuse the save twice", () => refusals > 1)
    left.reject(new ModRequestUnansweredError("the mod did not answer in time"))
    clock.at += 75_000
    isSilent = false
    await until("the answer to the save", () => answers.length === 1)
    expect(answers).toEqual([false])
    let isLaterDone = false
    void running.card(CARD_WORDS).then(() => {
      isLaterDone = true
    })
    await carried(() => isLaterDone)
    expect(sent.state).toEqual({ done: false, failed: true })

    const again = running.send(FIRST)
    await carried(() => again.state.done)
    const rows = await at.showing(WORDS)
    expect(rows.map(({ text }) => text.includes("\n  mark: "))).toEqual([true])
  },
)

test.each([
  ["as it takes the message", false, "takes", false],
  ["while the message waits for the running turn", false, "waits", false],
  ["once its note may be written, and before the line is there", true, "notes", false],
  ["once the name of its line is saved, and before the line is there", true, "names", false],
  [
    "once the name of its line is saved, and before the line is there, and its clock jumps a minute as it is given up",
    true,
    "names",
    true,
  ],
  ["once its line is there", false, "stores", false],
] as const)(
  "a message whose terminal is killed %s is in the conversation once, and says there that it may be a repeat: %p",
  async (_, isRepeat, point, jumpsAMinute) => {
    useRowGuard(30_000)
    const { clock, follows, passes, timers } = heldClock({ holdsLooks: true })
    const at = await conversation()
    const killed = new AbortController()
    const kills = (): Promise<never> => {
      killed.abort()
      return never()
    }
    const stores = (uuid: string, content: string): Promise<void> =>
      at.add({ type: "user", sessionId, uuid, origin: OWN, message: { role: "user", content } })
    const version = point === "notes" ? MOD_MIN_CLAUDE_VERSION : MOD_TURN_PROMPT_CLAUDE_VERSION
    const first = await startMod({
      version,
      clock,
      timers,
      readsHandoff: false,
      killed: killed.signal,
      append: kills,
      async submit({ text }, { enters }) {
        if (point === "takes") return await kills()
        if (point === "waits") return await never()
        const uuid = crypto.randomUUID()
        const cut = point === "names" ? { stores: kills } : {}
        await stores(uuid, await enters({ text, uuid, ...cut }))
        return await kills()
      },
      observe: (event) => running.session.observe(event),
      attribute: (row) => running.session.attributeRow(row),
    })
    const { server } = first
    const running: ReturnType<typeof busyProcess> = busyProcess(at, {
      holdsRequests: true,
      now: () => Math.trunc(performance.timeOrigin + performance.now()),
      link: {
        connected: server.connected,
        request: (...call) => {
          const answer = server.request(...call)
          if (point === "waits" && call[0] === "session.message") {
            void answer.then(kills, () => undefined)
          }
          return answer
        },
      },
    })
    let isGivenUp = false
    let hasTakenOver = false
    const jumps: { readonly isConnected: boolean; readonly jumpedMs: number }[] = []
    server.onGivenUp(() => {
      if (jumpsAMinute && !isGivenUp) {
        queueMicrotask(() => {
          const isConnected = server.connected()
          const before = Date.now()
          passes(A_MINUTE_MS)
          jumps.push({ isConnected, jumpedMs: Date.now() - before })
        })
      }
      isGivenUp = true
      running.session.modGivenUp()
    })
    server.onConnected(() => {
      if (!isGivenUp) return
      hasTakenOver = true
      follows()
    })
    let isShown = false
    let sleeping = 0
    const second = await startMod({
      version,
      clock: {
        async sleep(ms, options) {
          if (isAnswerLimit(ms)) return await clock.sleep(ms, options)
          sleeping += 1
          try {
            await clock.sleep(ms, options)
          } finally {
            sleeping -= 1
          }
        },
      },
      beside: first,
      async submit({ text }, { enters }) {
        const uuid = crypto.randomUUID()
        const said = await enters({ text, uuid })
        await stores(uuid, said)
        isShown = true
        return { text: said }
      },
    })
    const start = { cwd: first.directory, isInteractive: true }
    await first.run("session.start", start)
    await until("the first terminal's mod at the server", server.connected)
    await second.run("session.start", start)
    if (point === "waits" || point === "notes") {
      await first.run("turn.start", { text: "go", turnId: TURN })
      await first.request(TURN)
    }

    const sent = running.send(FIRST)
    await until("the end of the first terminal", () => killed.signal.aborted)
    let ranAheadMs = 0
    let looked = performance.now()
    const runsAhead = (): void => {
      const realMs = Math.floor(performance.now() - looked)
      looked += realMs
      if (hasTakenOver || sleeping === 0) return
      if (ranAheadMs === A_MINUTE_MS) {
        passes(realMs)
      } else {
        ranAheadMs += A_SECOND_MS
        passes(A_SECOND_MS)
      }
    }
    const isOver = ({ state }: typeof sent): boolean => state.done || state.failed
    await until("the end of the first send", () => {
      runsAhead()
      return isOver(sent)
    })
    const last = sent.state.failed ? running.send(FIRST) : sent
    await until("the other terminal at the link", () => {
      runsAhead()
      return hasTakenOver
    })
    await until("the message in the other terminal", () => isShown || isOver(last))
    await second.run("turn.start", { text: "next", turnId: "next" })
    await second.request("next")
    await until("the end of the send", () => isOver(last))
    const rows = await at.showing(WORDS)
    expect({ isDone: last.state.done, repeats: rows.map(saysRepeat), jumps }).toEqual({
      isDone: true,
      repeats: [isRepeat],
      jumps: jumpsAMinute ? [{ isConnected: false, jumpedMs: A_MINUTE_MS }] : [],
    })
  },
)

const CARDS = Array.from({ length: 10 }, (_, index) => `peer-card-${index}`)

async function sendCards(running: ReturnType<typeof busyProcess>, cards = CARDS) {
  const answered = new Set<string>()
  for (const [index, card] of cards.entries()) {
    void running.card(`words of ${card}`, card).then(
      () => answered.add(card),
      () => undefined,
    )
    await until(`the line of ${card}`, () => running.appends() === index + 1)
  }
  return answered
}

test("ten cards during one tool call: the frames of the two oldest are answered once their text is saved, and none is handled before a request", async () => {
  const at = await conversation()
  const running = busyProcess(at, { holdsRequests: true })
  const answered = await sendCards(running)
  await until("two answers", () => answered.size === 2)
  expect([...answered]).toEqual(CARDS.slice(0, 2))
  expect(await running.owed()).toEqual(CARDS.slice(0, 2))
  expect(await running.outcomes()).toEqual([])

  running.request()
  await until("all ten answers", () => answered.size === CARDS.length)
  await until("all ten records", async () => (await running.outcomes()).length === CARDS.length)
  expect(await running.owed()).toEqual([])
  expect(running.appends()).toBe(CARDS.length)
})

test("a saved card whose line a kill took away shows once at the next start, before newer mail", async () => {
  const at = await conversation()
  const killed = busyProcess(at, { holdsRequests: true, append: () => Promise.resolve("no-line") })
  await until("two saved cards", async () => {
    if (killed.appends() === 0) await sendCards(killed)
    return (await killed.owed()).length === 2
  })
  await killed.end()
  expect(await at.showing("words of peer-card")).toEqual([])

  const next = await restarted(at)
  await next.delivery.showOwed()
  await waitSettled("the card to end", next.card("words of newer mail", "newer"))
  await until("both saved cards", async () => (await next.owed()).length === 0)
  const rows = await at.showing("words of")
  expect(rows.map((row) => [/words of (.*)/.exec(row.text)?.[1], saysRepeat(row)])).toEqual([
    ["peer-card-0", true],
    ["peer-card-1", true],
    ["newer mail", false],
  ])
  await next.end()

  const last = await restarted(at)
  await last.delivery.showOwed()
  expect(await last.owed()).toEqual([])
  expect(last.appends()).toBe(0)
})

test("a saved card that comes again joins the one that waits", async () => {
  const at = await conversation()
  const running = busyProcess(at, { holdsRequests: true })
  const answered = await sendCards(running)
  await until("two answers", () => answered.size === 2)
  const again = running.card("words of peer-card-0", "peer-card-0")
  running.request()
  await waitSettled("the card that comes again to end", again)
  expect(running.appends()).toBe(CARDS.length)
  expect(await at.showing("words of peer-card-0")).toHaveLength(1)
})

test("a store that cannot save an open card leaves its frame unanswered", async () => {
  const at = await conversation()
  let fails = true
  const running = busyProcess(at, {
    holdsRequests: true,
    records: (records) => ({
      append: (address, batch) =>
        fails && batch.some(({ kind }) => kind === "owed")
          ? Promise.resolve({ kind: "unavailable", reason: "no space left" })
          : records.append(address, batch),
    }),
  })
  const answered = await sendCards(running, CARDS.slice(0, 9))
  await settled()
  expect(answered.size).toBe(0)
  fails = false
  await until("the first answer", () => answered.size === 1)
  expect(await running.owed()).toEqual(CARDS.slice(0, 1))
})

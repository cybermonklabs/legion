import { afterEach, describe, expect, jest, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import { IDEMPOTENCY_KEY_COMMITTED, legacyAgentSubject } from "@legion/contracts"
import { DispatchNoRouteError, DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import {
  asMessageFrame,
  cardCommand,
  DIRECT_POST,
  type DirectReplyStandIn,
  directReplyStandIn,
  ROUTE_TRIES,
} from "@legion/envoy-client/test/direct-reply-stand-in"
import { handledAttemptKey, typedInputReply } from "@legion/pi-shared/dispatch-user-turn"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { codexCardNotifier } from "../src/codex/codex-server"
import { CODEX_COMMAND_REFUSAL, createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import {
  type ChannelNotifier,
  claudeNotifier,
  createChannelDelivery,
  startChannelSession,
  userTurnDispatchClient,
} from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"
import { SessionIdentity } from "../src/session-identity"
import { StartupDeferral } from "../src/startup-deferral"
import {
  COMMAND_WAITING_MS,
  createUserTurnRouter,
  modelPicked,
  type UserTurnRouterOptions,
} from "../src/user-turn-router"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"
import { FakeNats, FakeNotifier, sessionOptions, useScratchState } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"
import { NO_TRANSCRIPT } from "./no-transcript"

const SESSION = "ses_claude"
const QUESTION = "What blocks the release?"
const ANSWER = "The migration guard.\nIt waits for the second replica."
const COMMAND = "/model anthropic/opus"

const frame = (body: string, mode: "btw" | "steer") =>
  personPostFrame({ session: SESSION, eventId: "evt-lost", postId: DIRECT_POST, body, mode })
const SIDE_QUESTION = frame(QUESTION, "btw")

const realFetch = globalThis.fetch
const stops: (() => Promise<void>)[] = []

afterEach(async () => {
  jest.useRealTimers()
  globalThis.fetch = realFetch
  for (const stop of stops.splice(0)) await stop()
})

const scratchState = useScratchState()

type Host = "Claude Code" | "Codex"

async function start(
  host: Host,
  standIn: DirectReplyStandIn,
  {
    linked = true,
    inPane = false,
    unread = 0,
    turnEnd,
    runCommand = async () => "",
  }: {
    readonly linked?: boolean
    readonly inPane?: boolean
    readonly unread?: number
    readonly turnEnd?: Promise<void>
    readonly runCommand?: () => Promise<string>
  } = {},
) {
  const directory = scratchState()
  const configPath = join(directory, "envoy.json")
  await writeFile(
    configPath,
    JSON.stringify({
      dispatch: { serverUrl: "http://dispatch.test", token: fixtureSecret("dsp") },
    }),
  )
  const configFile = sessionConfigFile("claude", { ENVOY_CONFIG_FILE: configPath })
  globalThis.fetch = standIn.fetchImpl
  const identity = new SessionIdentity(SESSION, "/tmp")
  const nats = new FakeNats()
  const rows: string[] = []
  const turns: string[] = []
  const cards: string[] = []
  const heldRows: string[] = []
  let reads = 0

  const answers: { [N in ModCallName]?: (args: ModCallArguments[N]) => Promise<unknown> } = {
    "model.fork": async () => ({ isAnswered: true, text: ANSWER }),
    "config.set": async ({ value }) => ({ value }),
    "command.run": async () => ({ text: await runCommand() }),
    "session.message": async ({ message }) => {
      const isRow = message.kind === "status"
      ;(isRow ? (inPane ? heldRows : rows) : turns).push(message.text)
      return isRow ? { as: "row", uuid: "row-notice" } : { as: "prompt" }
    },
  }
  const claude = modSession({
    link: {
      connected: () => linked,
      request: <N extends ModCallName>(call: N, args: ModCallArguments[N]) =>
        ((linked ? answers[call]?.(args) : undefined) ??
          Promise.reject(new Error(`unexpected mod call: ${call}`))) as Promise<ModCallResults[N]>,
    },
    warn: () => undefined,
  })
  const codex = createCodexDelivery({
    sessionId: () => identity.id,
    inboxDirectory: (session) => codexInboxDirectory(directory, session),
    synchronize: async () => {
      reads += 1
      if (reads <= unread) throw new StartupDeferral("the Codex transcript is still being read")
      return () => true
    },
    queue: async ({ content }) => {
      turns.push(content)
    },
    warn: () => undefined,
  })
  const pane: ChannelNotifier = {
    notification: async ({ content }) => {
      await turnEnd
      cards.push(content)
      return "taken"
    },
  }
  const notifier =
    host === "Codex"
      ? codexCardNotifier(codex.deliver)
      : claudeNotifier(claude, undefined, undefined, inPane ? pane : undefined)
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      configFile,
      connection: nats,
      notifier,
      router: (state, reply, taken, tell) => {
        const shared = {
          dispatch: (ms: number) => userTurnDispatchClient(identity, configFile, ms),
          reply,
          sessionId: () => identity.id,
          state,
          taken,
          tell,
          warn: () => undefined,
        } satisfies Partial<UserTurnRouterOptions>
        return host === "Codex"
          ? createCodexUserTurnRouter({
              ...shared,
              ask: async () => ANSWER,
              deliver: codex.deliver,
            })
          : createUserTurnRouter({
              ...NO_TRANSCRIPT,
              ...shared,
              effortPicked: () => undefined,
              refreshSettings: () => undefined,
              session: claude,
            })
      },
    }),
  )
  stops.push(async () => {
    await Promise.all([session.shutdown(), codex.stop()])
  })
  jest.useFakeTimers()
  return {
    heldRows,
    identity,
    reads: () => reads,
    rows,
    session,
    turns,
    told: () => [...rows, ...turns, ...cards],
    take: (raw: string) =>
      nats.emitRelay(SESSION, {
        subject: legacyAgentSubject(SESSION),
        seq: 1,
        raw,
        reply: "_INBOX.1",
      }),
  }
}

async function noMore(): Promise<void> {
  for (let left = 20; left > 0; left -= 1) await turn()
}

async function throughRouteWaits(
  standIn: DirectReplyStandIn,
  from: number,
  waiting: () => void = () => undefined,
): Promise<void> {
  await turnsUntil(`try ${from} at Dispatch`, () => standIn.tries.length >= from)
  for (let attempt = from + 1; attempt < from + ROUTE_TRIES; attempt += 1) {
    await noMore()
    waiting()
    await turnsUntil(`try ${attempt} at Dispatch`, () => standIn.tries.length >= attempt, {
      each: () => jest.advanceTimersByTime(50),
    })
  }
}

for (const { host, shown, outcome } of [
  { host: "Claude Code", shown: "with no turn", outcome: modelPicked("anthropic/opus") },
  {
    host: "Codex",
    shown: "as one new turn",
    outcome: typedInputReply(COMMAND, { error: CODEX_COMMAND_REFUSAL }) ?? "",
  },
] as const) {
  describe(`an answer that Dispatch did not store, in ${host}`, () => {
    test(`a side question's answer is told after the last try, once and ${shown}, with the command of its card`, async () => {
      const standIn = directReplyStandIn(() => "older build")
      const { rows, take, told, turns } = await start(host, standIn)

      take(SIDE_QUESTION)
      await throughRouteWaits(standIn, 1, () => expect(told()).toEqual([]))
      await turnsUntil("the notice", () => told().length > 0)
      await throughRouteWaits(standIn, 5)
      await noMore()

      expect(standIn.tries.map(({ body }) => body)).toEqual([
        ...Array(4).fill(ANSWER),
        ...Array(4).fill(undefined),
      ])
      expect({ rows: rows.length, turns: turns.length }).toEqual(
        host === "Codex" ? { rows: 0, turns: 1 } : { rows: 1, turns: 0 },
      )
      const [notice = ""] = told()
      expect(notice).toContain("did not store")
      expect(notice).toContain(QUESTION)
      expect(notice).toContain(ANSWER)
      expect(notice).toEndWith(`: ${cardCommand(SIDE_QUESTION, SESSION)}`)
    })

    test("an answer to a post in the form of a message is told after Dispatch refused it, with the command of its card", async () => {
      const standIn = directReplyStandIn(() => "unknown post")
      const { take, told } = await start(host, standIn)
      const raw = asMessageFrame(SIDE_QUESTION)

      take(raw)
      await turnsUntil("the notice", () => told().length > 0)
      await noMore()

      expect(standIn.tries.map(({ body }) => body)).toEqual([ANSWER, undefined])
      expect(told()).toHaveLength(1)
      const [notice = ""] = told()
      expect(notice).toContain("did not store your answer")
      expect(notice).toContain(ANSWER)
      expect(notice).toEndWith(`: ${cardCommand(raw, SESSION)}`)
    })

    test("an answer that a later try stores brings no notice", async () => {
      const standIn = directReplyStandIn((attempt) => (attempt === 1 ? "unavailable" : "stored"))
      const { take, told } = await start(host, standIn)

      take(SIDE_QUESTION)
      await turnsUntil("the first try", () => standIn.tries.length === 1)
      await turnsUntil("the second try", () => standIn.tries.length === 2, {
        each: () => jest.advanceTimersByTime(50),
      })
      await noMore()

      expect(told()).toEqual([])
    })

    // If this test fails because it is brittle, delete it.
    test("an answer whose write landed is said to be stored perhaps, with the command that reads the conversation", async () => {
      const standIn = directReplyStandIn(() => "landed")
      const { take, told } = await start(host, standIn)

      take(SIDE_QUESTION)
      await turnsUntil("the notice", () => told().length > 0)
      await noMore()

      expect(standIn.tries).toHaveLength(1)
      expect(told()).toHaveLength(1)
      const [notice] = told()
      expect(notice).not.toContain("did not store")
      expect(notice).toContain("may have stored")
      expect(notice).toContain(`dispatch read --comment ${DIRECT_POST}`)
      expect(notice).toContain(ANSWER)
    })

    test("a command's outcome is told with the command after the last try", async () => {
      const standIn = directReplyStandIn(() => "older build", COMMAND)
      const { take, told } = await start(host, standIn)
      const raw = frame(COMMAND, "steer")

      take(raw)
      await throughRouteWaits(standIn, 1, () => expect(told()).toEqual([]))
      await turnsUntil("the notice", () => told().length > 0)
      await noMore()

      expect(standIn.tries.map(({ body }) => body)).toEqual(Array(4).fill(outcome))
      expect(told()).toHaveLength(1)
      const [notice] = told()
      expect(notice).toContain(COMMAND)
      expect(notice).toContain(outcome)
      expect(notice).toEndWith(`: ${cardCommand(raw, SESSION)}`)
    })

    for (const [ending, end] of [
      ["shut down", ({ session }) => void session.shutdown()],
      ["moved to another id", ({ identity }) => identity.set("ses_after_clear")],
    ] as const satisfies readonly (readonly [
      string,
      (started: Awaited<ReturnType<typeof start>>) => void,
    ])[]) {
      test(`a session that ${ending} before the last try is told nothing`, async () => {
        const standIn = directReplyStandIn(() => "older build")
        const started = await start(host, standIn)

        started.take(SIDE_QUESTION)
        await turnsUntil("the first try", () => standIn.tries.length === 1)
        end(started)
        await throughRouteWaits(standIn, 1)
        await throughRouteWaits(standIn, 5)
        await noMore()

        expect(started.told()).toEqual([])
      })
    }
  })
}

for (const linked of [true, false]) {
  const pane = `Claude Code pane with ${linked ? "a" : "no"} link to the mod`

  test(`an idle ${pane} gets the notice as a queued card, once`, async () => {
    const standIn = directReplyStandIn(() => "older build")
    const { heldRows, take, told } = await start("Claude Code", standIn, {
      inPane: true,
      linked,
    })

    take(SIDE_QUESTION)
    await throughRouteWaits(standIn, 1, () => expect(told()).toEqual([]))
    await turnsUntil("the notice", () => told().length + heldRows.length > 0)
    await noMore()

    expect(told()).toEqual([expect.stringContaining("did not store")])
    expect(heldRows).toEqual([])
  })
}

test("a Claude Code pane gets the notice of an answer lost during a turn once, when the bridge hands it over after the turn", async () => {
  const standIn = directReplyStandIn(() => "older build")
  const running = Promise.withResolvers<void>()
  const { heldRows, take, told } = await start("Claude Code", standIn, {
    inPane: true,
    turnEnd: running.promise,
  })

  take(SIDE_QUESTION)
  await throughRouteWaits(standIn, 1)
  await throughRouteWaits(standIn, 5)
  await noMore()
  expect({ told: told(), heldRows }).toEqual({ told: [], heldRows: [] })

  running.resolve()
  await turnsUntil("the notice", () => told().length > 0)
  await noMore()
  expect(told()).toEqual([expect.stringContaining("did not store")])
  expect(heldRows).toEqual([])
})

const second = () => jest.advanceTimersByTime(1_000)

for (const unread of [1, 3]) {
  test(`a Codex session whose transcript is unread at ${unread} of the notice's tries is told once`, async () => {
    const standIn = directReplyStandIn(() => "older build")
    const { reads, take, turns } = await start("Codex", standIn, { unread })

    take(SIDE_QUESTION)
    await throughRouteWaits(standIn, 1)
    await turnsUntil("the first try of the notice", () => reads() > 0)
    await turnsUntil("the notice", () => turns.length > 0, { each: second })
    second()
    await noMore()

    expect(turns).toEqual([expect.stringContaining(ANSWER)])
    expect(reads()).toBe(unread + 1)
  })
}

test("a Codex session that ends while its transcript is unread gets no further try of the notice", async () => {
  const standIn = directReplyStandIn(() => "older build")
  const { identity, reads, take, told } = await start("Codex", standIn, { unread: 100 })

  take(SIDE_QUESTION)
  await throughRouteWaits(standIn, 1)
  await turnsUntil("the first try of the notice", () => reads() > 0)
  await noMore()
  identity.set("ses_after_clear")
  for (let left = 3; left > 0; left -= 1) {
    second()
    await noMore()
  }

  expect(reads()).toBe(1)
  expect(told()).toEqual([])
})

test("a lost word that a command still runs brings no notice, and its lost outcome brings one", async () => {
  const body = "/compact keep the plan"
  const outcome = "Done: 42 entries."
  const running = Promise.withResolvers<string>()
  const standIn = directReplyStandIn(() => "older build", body)
  let ran = false
  const { take, told } = await start("Claude Code", standIn, {
    runCommand: () => {
      ran = true
      return running.promise
    },
  })

  take(frame(body, "steer"))
  await turnsUntil("the command to run", () => ran)
  jest.advanceTimersByTime(COMMAND_WAITING_MS)
  await throughRouteWaits(standIn, 1)
  await noMore()
  expect(told()).toEqual([])

  running.resolve(outcome)
  await throughRouteWaits(standIn, 5)
  await turnsUntil("the notice", () => told().length > 0)
  expect(told()).toEqual([expect.stringContaining(`The outcome was:\n\`\`\`\n${outcome}\n`)])
})

for (const { post, error, settlement, notice } of [
  {
    post: "landed is told",
    error: new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "POST", "/direct-replies"),
    settlement: "done" as const,
    notice: "may have stored the outcome of this command",
  },
  {
    post: "was not stored is not told, since its frame comes again",
    error: new DispatchNoRouteError(),
    settlement: "nak" as const,
    notice: undefined,
  },
]) {
  test(`the refusal of a returned command that ${post}`, async () => {
    const file = userTurnStateFile(scratchState(), SESSION)
    const state = userTurnState(file, await readUserTurnState(file))
    await state.queueCommand(handledAttemptKey(DIRECT_POST, 1))
    const told: unknown[] = []
    const delivery = createChannelDelivery({
      identity: new SessionIdentity(SESSION, "/tmp"),
      notifier: new FakeNotifier(),
      reply: () => Promise.reject(error),
      routing: () => ({
        router: {
          prepare: async () => undefined,
          observe: () => undefined,
          answersPosted: async () => undefined,
          idle: async () => undefined,
        },
        state,
      }),
      tell: (words, session) => told.push({ notice: words, session }),
      stderr: () => undefined,
    })

    const taken = await delivery.enqueue(
      { subject: legacyAgentSubject(SESSION), raw: frame(COMMAND, "steer") },
      { isOpen: () => true, started: () => undefined, replyOnClose: () => undefined },
    )

    if (typeof taken !== "object" || !("settlement" in taken))
      throw new Error(`the command ended as ${String(taken)}`)
    expect({ settlement: await taken.settlement, told }).toEqual({
      settlement,
      told:
        notice === undefined ? [] : [{ notice: expect.stringContaining(notice), session: SESSION }],
    })
  })
}

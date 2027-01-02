import { expect, jest, test } from "bun:test"
import { unwatchFile } from "node:fs"
import { readFile } from "node:fs/promises"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { type HostRecord, projectRecords } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import type { HostWord } from "@legion/envoy-client/host/session-transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { claudeMailHarness } from "../src/claude-mail-harness"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import {
  type ChannelSession,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { agentMailTo } from "./agent-mail"
import { FakeNotifier, noMod, sessionOptions, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import type { StandInLibrary } from "./stand-in-library"

isolatePaneEnvironment()

const scratchState = useScratchState()

function notices(notifier: FakeNotifier, heading: string, isOfRecords = false): string[] {
  return notifier.notifications
    .filter(
      ({ content, eventId, line }) =>
        eventId === undefined &&
        (line?.of === "records") === isOfRecords &&
        content.includes(heading),
    )
    .map((written) => written.content)
}

const LEFT = "ses_store_left"
const NEXT = "ses_store_next"
const LATER = "ses_store_later"
const HEARTBEAT_MS = 10_000
const FOLLOWED = "notifications.dispatch.issue.DSP-1"

class SavingStore {
  readonly saved: HostRecord[] = []
  refusals = 0
  isOpened = false

  constructor(
    readonly sessionId: string,
    public answers: boolean,
  ) {}

  #view() {
    return projectRecords({ sessionId: this.sessionId, journalId: this.sessionId }, this.saved)
  }

  follows(): readonly string[] | undefined {
    const view = this.#view()
    return view.kind === "found" ? savedFollows(view.value).state?.topics : undefined
  }

  readonly open: OpenHostRecords = async ({ binding }) => {
    this.isOpened = true
    const view = this.#view()
    if (view.kind !== "found") return view
    const absent = async () => ({ kind: "absent" }) as const
    const records: DeliveryRecords = {
      capability: "confirmed",
      read: async () => this.#view(),
      findRow: absent,
      findRepeat: absent,
      confirmRow: absent,
      prepareCard: async (_identity, content) => ({ kind: "found", value: content }),
      appendIf: async () => ({ kind: "refused" }),
      append: async (_binding, batch) => {
        if (!this.answers) {
          this.refusals += 1
          return { kind: "unavailable", reason: `the store of ${binding.sessionId} is full` }
        }
        this.saved.push(...batch)
        return {
          kind: "committed",
          receipt: {
            binding,
            journal: { journalId: binding.journalId, incarnation: "memory" },
            frontier: { kind: "entry", entryId: "entry", ordinal: this.saved.length },
            fence: { kind: "local" },
          },
        }
      },
    }
    return { kind: "found", value: { records, view: view.value } }
  }
}

function pass(): void {
  jest.advanceTimersByTime(1_000)
}

interface RefusingStoreRig {
  readonly session: ChannelSession
  readonly left: SavingStore
  readonly next: SavingStore
  readonly told: (heading: "unavailable" | "restored") => readonly string[]
  readonly hasPath: (sessionId: string) => boolean
  readonly passes: (seconds: number) => Promise<void>
  readonly until: (what: string, done: () => boolean) => Promise<void>
  readonly betweenHeartbeats: () => Promise<void>
  readonly goTo: (sessionId: string, isFork?: boolean) => Promise<void>
  readonly openPathOf: (sessionId: string, each?: () => void) => Promise<void>
  readonly messageWaits: (sessionId: string) => Promise<() => HostWord | undefined>
}

async function inSessionOfRefusingStore(
  { nextAnswers }: { readonly nextAnswers: boolean },
  run: (rig: RefusingStoreRig) => Promise<void>,
): Promise<void> {
  jest.useFakeTimers()
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, process.pid)
  await writeSessionHandoff(handoff, LEFT)
  const left = new SavingStore(LEFT, false)
  const next = new SavingStore(NEXT, nextAnswers)
  const later = new SavingStore(LATER, true)
  const storeOf = (id: string) => [left, next].find(({ sessionId }) => sessionId === id) ?? later
  const envoy = new StandInEnvoy()
  const notifier = new FakeNotifier()
  const startedAt = Date.now()
  const identity = new SessionIdentity(LEFT, "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      native: envoy.options(claudeMailHarness(noMod())),
      notifier,
      heartbeatMs: HEARTBEAT_MS,
      handoffPid: process.pid,
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: (request) => storeOf(request.binding.sessionId).open(request),
      },
    }),
  )
  unwatchFile(handoff)
  const fileTurn = async (): Promise<void> => {
    await readFile(handoff)
  }
  const passes = async (seconds: number): Promise<void> => {
    for (let passed = 0; passed < seconds; passed += 1) {
      pass()
      await fileTurn()
    }
  }
  const state = (): string =>
    `in ${identity.id}; refused saves: ${left.refusals} in ${LEFT}, ${next.refusals} in ${NEXT}; ` +
    `the store of ${NEXT} was ${next.isOpened ? "opened" : "not opened"}`
  const until = (what: string, done: () => boolean): Promise<void> =>
    turnsUntil(what, done, { state, each: pass, turn: fileTurn })
  const betweenHeartbeats = (): Promise<void> =>
    until(
      "the middle between two heartbeats",
      () => (Date.now() - startedAt) % HEARTBEAT_MS === HEARTBEAT_MS / 2,
    )
  const pathOf = (sessionId: string): StandInLibrary | undefined =>
    envoy.libraries.findLast(
      (library) => library.options.session === sessionId && !library.isClosed,
    )
  const hasPath = (sessionId: string): boolean => pathOf(sessionId) !== undefined
  const openPathOf = (sessionId: string, each = pass): Promise<void> =>
    turnsUntil(`the path of ${sessionId}`, () => hasPath(sessionId), {
      state,
      each,
      turn: fileTurn,
    })
  const messageWaits = async (sessionId: string): Promise<() => HostWord | undefined> => {
    await openPathOf(sessionId)
    let word: HostWord | undefined
    const topic = legacyAgentSubject(sessionId)
    void pathOf(sessionId)
      ?.give(`evt-${sessionId}`, agentMailTo(topic, `evt-${sessionId}`))
      .then((said) => {
        word = said
      })
    return () => word
  }
  const goTo = async (sessionId: string, isFork?: boolean): Promise<void> => {
    await writeSessionHandoff(handoff, sessionId, isFork)
    await until(`the change to ${sessionId}`, () => identity.id === sessionId)
  }
  const end = async (): Promise<void> => {
    let isOver = false
    const ending = session.shutdown().finally(() => {
      isOver = true
    })
    await until("the session's end", () => isOver)
    await ending
  }
  try {
    void session.follow([FOLLOWED])
    await until("a refused save of the first session", () => left.refusals > 0)
    await run({
      session,
      left,
      next,
      told: (heading) => notices(notifier, `Envoy inbound ${heading}`, true),
      hasPath,
      passes,
      until,
      betweenHeartbeats,
      goTo,
      openPathOf,
      messageWaits,
    })
  } catch (error) {
    await end().catch(() => undefined)
    throw error
  }
  await end()
}

test("a save that the store of a left session still refuses is no outage of the next session", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ left, goTo, messageWaits, told, passes }) => {
      await goTo(NEXT)
      const word = await messageWaits(NEXT)
      const refusedBefore = left.refusals
      await passes(62)
      expect(left.refusals).toBeGreaterThan(refusedBefore)
      expect(word()).toBeUndefined()
      expect(told("unavailable")).toEqual([])
    },
  )
}, 30_000)

test("a session whose store refuses its saves while a message waits is told so once, and told when the store answers again", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ next, goTo, openPathOf, messageWaits, told, passes, until }) => {
      await goTo(NEXT)
      await openPathOf(NEXT)
      next.answers = false
      const word = await messageWaits(NEXT)
      await until("a refused save", () => next.refusals > 0)
      expect(told("unavailable")).toEqual([])
      await passes(62)
      expect(told("unavailable")).toHaveLength(1)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)
      expect(word()).toBeUndefined()

      next.answers = true
      await until("the store's answers told", () => told("restored").length > 0)
      await passes(62)
      expect(told("restored")).toHaveLength(1)
      expect(told("unavailable")).toHaveLength(1)
    },
  )
}, 30_000)

test("a save that the store of a left session takes at last ends no outage of the fork after it", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: false },
    async ({ left, next, goTo, told, until, passes }) => {
      await goTo(NEXT, true)
      await until("the fork's outage told", () => told("unavailable").length > 0)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)

      left.answers = true
      await until("the left session's follow saved", () => left.saved.length > 0)
      await passes(62)
      expect(told("restored")).toEqual([])
      expect(told("unavailable")).toHaveLength(1)

      next.answers = true
      await until("the fork's follow saved", () => next.saved.length > 0)
      expect(next.follows()).toEqual([FOLLOWED])
      expect(told("restored")).toHaveLength(1)
    },
  )
}, 30_000)

test("the outage of a left fork is told there once that fork is open again, and not in the next session", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: false },
    async ({ next, goTo, told, until, passes }) => {
      await goTo(NEXT, true)
      await until("a refused save of the fork", () => next.refusals > 0)
      await goTo(LATER)
      await passes(62)
      expect(told("unavailable")).toEqual([])

      await goTo(NEXT)
      await until("the fork's outage told", () => told("unavailable").length > 0)
      await passes(62)
      expect(told("unavailable")).toHaveLength(1)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)
    },
  )
}, 30_000)

test("a fork told that its records do not answer is told that they do once it is open again, and the next session is not", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: false },
    async ({ next, goTo, openPathOf, told, until }) => {
      await goTo(NEXT, true)
      await until("the fork's outage told", () => told("unavailable").length > 0)

      await goTo(LATER)
      await openPathOf(LATER)
      next.answers = true
      await until("the fork's follow saved", () => next.saved.length > 0)
      expect(told("restored")).toEqual([])

      await goTo(NEXT)
      await openPathOf(NEXT)
      expect(told("restored")).toHaveLength(1)
      expect(told("unavailable")).toHaveLength(1)
    },
  )
}, 30_000)

test("a session opened again while its store still refuses the follow that it left keeps that follow, and saves its end at last", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ session, left, goTo, openPathOf, until }) => {
      await goTo(NEXT)
      await openPathOf(NEXT)
      expect(session.topics()).not.toContain(FOLLOWED)

      await goTo(LEFT)
      await until("the follow that it left", () => session.topics().includes(FOLLOWED))
      expect(left.saved).toEqual([])

      void session.unfollow([FOLLOWED])
      left.answers = true
      await until("the end of the follow saved", () => left.follows()?.length === 0)
    },
  )
}, 30_000)

test("a fork saves its follows and opens its path while the store of the session that it left refuses", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ left, next, goTo, openPathOf, until }) => {
      await goTo(NEXT, true)
      await openPathOf(NEXT)
      expect(next.follows()).toEqual([FOLLOWED])
      expect(left.saved).toEqual([])

      left.answers = true
      await until("the left session's follow saved", () => left.saved.length > 0)
      expect(left.follows()).toEqual([FOLLOWED])
    },
  )
}, 30_000)

test("a fork whose own store refuses its first save is told so after a minute, and opens its path as soon as that save goes through", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: false },
    async ({ next, goTo, hasPath, openPathOf, told, until, betweenHeartbeats, passes }) => {
      await goTo(NEXT, true)
      await until("a refused save of the fork", () => next.refusals > 0)
      await passes(62)
      expect(told("unavailable")).toHaveLength(1)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)
      expect(hasPath(NEXT)).toBe(false)

      await betweenHeartbeats()
      next.answers = true
      jest.advanceTimersByTime(250)
      await openPathOf(NEXT, () => undefined)
      expect(next.follows()).toEqual([FOLLOWED])
      expect(told("restored")).toHaveLength(1)
      expect(told("unavailable")).toHaveLength(1)
    },
  )
}, 30_000)

test.each([
  ["a fork whose own store refuses its first save", NEXT],
  ["a session that gives up a follow while its store refuses", LEFT],
])(
  "%s does not hold back the session after it",
  async (_which, sessionId) => {
    useRowGuard(30_000)
    await inSessionOfRefusingStore(
      { nextAnswers: false },
      async ({ session, next, goTo, openPathOf, until }) => {
        if (sessionId === NEXT) {
          await goTo(NEXT, true)
          await until("a refused save of the fork", () => next.refusals > 0)
        } else {
          void session.unfollow([FOLLOWED])
        }
        await goTo(LATER)
        await openPathOf(LATER)
      },
    )
  },
  30_000,
)

import { describe, expect, test } from "bun:test"
import { utimesSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { FOLLOW_NOT_SAVED } from "@legion/envoy-client/delivery-ledger"
import { LEFT_ELSEWHERE } from "@legion/envoy-client/host/follow-answers"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler"
import { createListenerModel } from "@legion/envoy-client/test/listener-model"
import { FakeNotifier, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  act,
  acted,
  type ClaudeProcess,
  type ClaudeProduct,
  choicesOf,
  dispatchRemoval,
  mail,
  type ReadFault,
  started,
  takeDueTimers,
  takeFrame,
  useScheduledClaude,
  type WriteHold,
} from "./scheduled-claude"

mockScheduledFileSystem()
mockScheduledFileWatch()
mockScheduledTimers()
const { startChannelSession } = await import("../src/envoy-channel-server")
const { SessionIdentity } = await import("../src/session-identity")
const product: ClaudeProduct = {
  startChannelSession,
  identity: (sessionID) => new SessionIdentity(sessionID, "/tmp"),
}

isolatePaneEnvironment()

const scratchState = useScratchState()

const scheduledClaude = useScheduledClaude()

const HEARTBEAT_MS = 60_000

const SESSION = "ses_two_processes"

const TEAM = "notifications.team.two-processes"

const OTHER_TEAM = "notifications.team.two-processes-other"

const WIDE = `${TEAM}.>`

const ISSUE = "notifications.dispatch.issue.INFRA-13.>"

const MAIL = "two-processes-mail"

const unreadable: ReadFault = async () => ({ kind: "unavailable", reason: "the disk is away" })

const shownBy = (notifier: FakeNotifier, label = MAIL): number =>
  notifier.notifications.filter(({ content }) => content.includes(label)).length

class StuckNotifier extends FakeNotifier {
  override async notification(...sent: Parameters<FakeNotifier["notification"]>): Promise<void> {
    await super.notification(...sent)
    await new Promise<never>(() => undefined)
  }
}

async function twoProcesses({
  firstNotifier = new FakeNotifier(),
  isFollowedFirst = false,
}: {
  readonly firstNotifier?: FakeNotifier
  readonly isFollowedFirst?: boolean
} = {}) {
  const stateDirectory = scratchState()
  const listener = createListenerModel()
  let fault: ReadFault | undefined
  let hold: WriteHold | undefined
  let follows = 0
  const reads: string[] = []
  const scheduled = scheduledClaude(listener, {
    seed: 181,
    product,
    readFault: async (sessionID, process) => {
      reads.push(sessionID)
      return sessionID === SESSION ? await fault?.(sessionID, process) : undefined
    },
    writeHold: (process, batch) => hold?.(process, batch),
  })
  const { scheduler, start } = scheduled
  const open = (claude: ClaudeProcess, notifier: FakeNotifier) =>
    started(scheduler, claude, stateDirectory, SESSION, { notifier, handoffPid: claude.pid })
  const first = start("p1", { offset: 1_000 })
  const one = await open(first, firstNotifier)
  const follow = (topic: string) => {
    follows += 1
    return acted(scheduler, first, `follow-${follows}`, () => one.follow([topic]))
  }
  if (isFollowedFirst) await follow(TEAM)
  const second = start("p2", { offset: 2_000 })
  const notifier = new FakeNotifier()
  const two = await open(second, notifier)
  const pass = async (ms: number, ...processes: readonly ClaudeProcess[]) => {
    await scheduler.advance(ms)
    for (const { process } of processes) {
      await takeDueTimers(scheduler, process.name)
      await scheduler.settle()
    }
  }
  const begin = async <T>(claude: ClaudeProcess, what: string, call: () => Promise<T>) => {
    const { pending } = await act(scheduler, claude, what, call)
    const { name } = claude.process
    return () => scheduler.drive(`${name}'s ${what}`, pending, choicesOf(name, "write"))
  }
  return {
    ...scheduled,
    begin,
    stateDirectory,
    listener,
    first,
    one,
    second,
    two,
    notifier,
    firstNotifier,
    open,
    pass,
    reads,
    fail: (next: ReadFault | undefined) => {
      fault = next
    },
    holdReads(only?: ClaudeProcess) {
      const answer = Promise.withResolvers<undefined>()
      fault = async (_session, process) =>
        only === undefined || process === only.process.name ? await answer.promise : undefined
      return () => {
        fault = undefined
        answer.resolve(undefined)
      }
    },
    holdWrites: (next: WriteHold | undefined) => {
      hold = next
    },
    follow,
    bring: async (
      claude: ClaudeProcess,
      storedAt = claude.process.now(),
      label = MAIL,
      sequence = 1,
    ) => {
      await scheduler.inject(`${claude.process.name}:${label}`, () =>
        mail(claude, SESSION, label, sequence, storedAt, TEAM),
      )
      await takeFrame(scheduler, claude)
      await scheduler.settle()
    },
    answers: (claude: ClaudeProcess) =>
      claude.connection
        .repliesOn(`_INBOX.${MAIL}`)
        .filter((answer) => answer !== "received" && answer !== "progress"),
    isOnRow: (topic: string) => listener.row(SESSION)?.topics.includes(topic),
  }
}

describe("the topics of a session with two live processes", () => {
  test("a follow in one process stays on the listener's row through the other one's heartbeat, and both follow the topic", async () => {
    const { first, one, second, two, pass, follow, isOnRow } = await twoProcesses()
    await follow(TEAM)
    await pass(HEARTBEAT_MS, second, first)
    expect({
      row: isOnRow(TEAM),
      followed: [one, two].map((session) => session.topics().includes(TEAM)),
    }).toEqual({ row: true, followed: [true, true] })
  })

  test("a follow in one process between the other one's two reads at a heartbeat stays on the listener's row", async () => {
    const { scheduler, listener, second, follow, isOnRow } = await twoProcesses()
    await scheduler.advance(HEARTBEAT_MS)
    const read = listener.holdNext(
      ({ process, op }) => process === "p2" && op === "read",
      "before-apply",
    )
    await takeDueTimers(scheduler, second.process.name)
    await read.reached
    await follow(TEAM)
    read.release()
    await scheduler.settle()
    expect(isOnRow(TEAM)).toBe(true)
  })

  test.each(["a heartbeat", "a registration for another reason"] as const)(
    "a topic that one process left is not put back by %s of the other",
    async (what) => {
      const { scheduler, first, one, second, two, pass, follow, isOnRow } = await twoProcesses()
      await follow(TEAM)
      await pass(HEARTBEAT_MS, second)
      const before = { row: isOnRow(TEAM), followed: two.topics().includes(TEAM) }
      await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
      if (what === "a heartbeat") await pass(HEARTBEAT_MS, second)
      else await acted(scheduler, second, "capabilities", async () => two.capabilitiesChanged())
      await scheduler.settle()
      expect({
        before,
        after: { row: isOnRow(TEAM), followed: two.topics().includes(TEAM) },
      }).toEqual({
        before: { row: true, followed: true },
        after: { row: false, followed: false },
      })
    },
  )

  test("an unsubscribe in one process ends a topic that only the other one was asked for", async () => {
    const { scheduler, first, one, second, two, pass, follow, isOnRow } = await twoProcesses()
    await follow(TEAM)
    await pass(HEARTBEAT_MS, second)
    const answer = await acted(scheduler, second, "unfollow", () => two.unfollow([TEAM]))
    await pass(HEARTBEAT_MS, first, second)
    expect({ answer, row: isOnRow(TEAM), followed: one.topics().includes(TEAM) }).toEqual({
      answer: { removed: [TEAM], kept: [] },
      row: false,
      followed: false,
    })
  })

  test.each([
    ["refuses", unreadable],
    ["does not answer", () => new Promise<never>(() => undefined)],
  ] as const)(
    "a saved list that %s takes no topic off the listener's row, and the topic is followed once it can be read",
    async (_how, fault) => {
      const { second, two, pass, fail, follow, isOnRow } = await twoProcesses()
      await follow(TEAM)
      let isAway = true
      const back = Promise.withResolvers<undefined>()
      fail((...asked) => (isAway ? Promise.race([fault(...asked), back.promise]) : back.promise))
      for (let beat = 0; beat < 2; beat += 1) {
        await pass(HEARTBEAT_MS, second)
        await pass(12_000, second)
      }
      const away = { row: isOnRow(TEAM), followed: two.topics().includes(TEAM) }
      isAway = false
      back.resolve(undefined)
      await pass(HEARTBEAT_MS, second)
      await pass(HEARTBEAT_MS, second)
      expect({
        away,
        back: { row: isOnRow(TEAM), followed: two.topics().includes(TEAM) },
      }).toEqual({
        away: { row: true, followed: false },
        back: { row: true, followed: true },
      })
    },
  )

  test("a follow in one process while another one starts is taken over with its time, so a message from before it is not shown", async () => {
    const { scheduler, stateDirectory, listener, start, kill, ...world } = await twoProcesses()
    const { first, second, follow, bring, answers } = world
    kill(second)
    const storedAt = first.process.now()
    await scheduler.advance(20_000)
    const third = start("p3", { offset: 3_000 })
    const notifier = new FakeNotifier()
    const read = listener.holdNext(
      ({ process, op }) => process === "p3" && op === "read",
      "before-apply",
    )
    const { pending } = await act(scheduler, third, "start", () =>
      third.start(stateDirectory, SESSION, { notifier }),
    )
    await read.reached
    await follow(TEAM)
    read.release()
    const three = await scheduler.drive("p3's start", pending, choicesOf("p3", "write"))
    await scheduler.settle()
    await bring(third, storedAt)
    expect({
      followed: three.topics().includes(TEAM),
      shown: shownBy(notifier),
      answers: answers(third),
    }).toEqual({ followed: true, shown: 0, answers: ["done"] })
  })

  test.each([
    ["no topic", []],
    ["another topic", [OTHER_TEAM]],
  ])(
    "a start that cannot read the saved list leaves the other process's new topic on the listener's row, and follows it with its time once the list answers, where the session followed %s before",
    async (_, before) => {
      const { scheduler, stateDirectory, listener, start, kill, ...world } = await twoProcesses()
      const { first, second, pass, fail, follow, bring, answers, isOnRow } = world
      for (const topic of before) await follow(topic)
      kill(second)
      const storedAt = first.process.now()
      await scheduler.advance(20_000)
      const third = start("p3", { offset: 3_000 })
      const notifier = new FakeNotifier()
      const read = listener.holdNext(
        ({ process, op }) => process === "p3" && op === "read",
        "before-apply",
      )
      const { pending } = await act(scheduler, third, "start", () =>
        third.start(stateDirectory, SESSION, { notifier }),
      )
      await read.reached
      await follow(TEAM)
      fail(unreadable)
      read.release()
      const takeWrites = async (): Promise<void> => {
        await scheduler.settle()
        for (let next = write(); next !== undefined; next = write()) {
          await scheduler.take(next.id)
          await scheduler.settle()
        }
      }
      const write = () => scheduler.choices().find(choicesOf("p3", "write"))
      await takeWrites()
      const onRowWhileAway = isOnRow(TEAM)
      fail(undefined)
      await pass(1_000, third)
      await takeWrites()
      const three = await scheduler.drive("p3's start", pending, choicesOf("p3", "write"))
      for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, third)
      await bring(third, storedAt)
      expect({
        onRowWhileAway,
        back: { row: isOnRow(TEAM), followed: three.topics().includes(TEAM) },
        shown: shownBy(notifier),
        answers: answers(third),
      }).toEqual({
        onRowWhileAway: true,
        back: { row: true, followed: true },
        shown: 0,
        answers: ["done"],
      })
    },
  )

  test.each([
    ["a topic below it stays", [`${TEAM}.a`], [WIDE], [`${TEAM}.a`]],
    ["a topic below it that the other one follows stays", [WIDE], [`${TEAM}.b`], [`${TEAM}.b`]],
    ["its base stays where the other one asked for that by its name", [WIDE], [TEAM], [TEAM]],
  ])(
    "an unsubscribe of a wide topic ends it in both, and %s",
    async (_what, own, others, stays) => {
      const { scheduler, first, one, second, two, pass, follow, isOnRow } = await twoProcesses()
      await acted(scheduler, second, "follow", () => two.follow(own))
      for (const topic of others) await follow(topic)
      await pass(HEARTBEAT_MS, second)
      const { removed } = await acted(scheduler, second, "unfollow", () => two.unfollow([WIDE]))
      for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, first, second)
      const inTeam = (topics: readonly string[]) => topics.filter((each) => each.startsWith(TEAM))
      expect({
        isRemoved: removed.includes(WIDE),
        row: [TEAM, WIDE, `${TEAM}.a`, `${TEAM}.b`].filter(isOnRow),
        followed: [one, two].map((session) => inTeam(session.topics())),
      }).toEqual({ isRemoved: true, row: stays, followed: [stays, stays] })
    },
  )

  test.each([
    ["ends a topic that only the list gives it", 10_000, false],
    ["leaves a topic that the other process followed in the same second", 1_000, true],
    ["leaves a topic that the other process followed after it was asked for", -60_000, true],
  ])(
    "a removal by Dispatch while this process reads the saved list %s",
    async (_what, afterTheFollow, stays) => {
      const { scheduler, first, one, second, two, pass, follow, holdReads, isOnRow } =
        await twoProcesses()
      const askedAt = first.process.now() + afterTheFollow
      await follow(ISSUE)
      const release = holdReads()
      await pass(HEARTBEAT_MS, second)
      await scheduler.inject("p2:removal", async () =>
        dispatchRemoval(second, SESSION, "two-processes-removal", askedAt, [ISSUE]),
      )
      await takeFrame(scheduler, second)
      await scheduler.settle()
      release()
      await scheduler.settle()
      for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, first, second)
      expect({
        row: isOnRow(ISSUE),
        followed: [one, two].map((session) => session.topics().includes(ISSUE)),
      }).toEqual({ row: stays, followed: [stays, stays] })
    },
  )

  test.each([
    ["before its next read, and the answer does not name it", false, []],
    ["while the read of its own follow is open, and the answer names it", true, [TEAM]],
  ] as const)(
    "a known limit: a topic that the other process follows stays in both where this one is asked to unsubscribe it %s",
    async (_what, isFollowing, removed) => {
      const { scheduler, first, one, second, two, begin, pass, follow, holdReads, isOnRow } =
        await twoProcesses()
      await follow(TEAM)
      const release = isFollowing ? holdReads() : undefined
      const followed = isFollowing
        ? await begin(second, "follow", () => two.follow([TEAM]))
        : undefined
      const unfollowed = await begin(second, "unfollow", () => two.unfollow([TEAM]))
      release?.()
      await followed?.()
      const answer = await unfollowed()
      await scheduler.settle()
      for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, second, first)
      expect({
        answer,
        row: isOnRow(TEAM),
        followed: [one, two].map((session) => session.topics().includes(TEAM)),
      }).toEqual({ answer: { removed, kept: [] }, row: true, followed: [true, true] })
    },
  )

  test("a known loss: a topic that the other process was asked for by its name ends in both where this one is asked to unsubscribe its wide form before its next read", async () => {
    const { scheduler, first, one, second, two, pass, follow, isOnRow } = await twoProcesses()
    await acted(scheduler, second, "follow", () => two.follow([WIDE]))
    await pass(HEARTBEAT_MS, first)
    await follow(TEAM)
    await acted(scheduler, second, "unfollow", () => two.unfollow([WIDE]))
    for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, first, second)
    expect({
      row: [TEAM, WIDE].filter(isOnRow),
      followed: [one, two].map((session) => session.topics().includes(TEAM)),
    }).toEqual({ row: [], followed: [false, false] })
  })

  test("a topic that the other process follows and leaves between two reads that are open at once is not followed again", async () => {
    const { scheduler, first, one, second, two, begin, pass, fail, follow, isOnRow } =
      await twoProcesses()
    await follow(TEAM)
    const answers = [Promise.withResolvers<undefined>(), Promise.withResolvers<undefined>()]
    let asked = 0
    fail(async () => {
      asked += 1
      return await answers[asked - 1]?.promise
    })
    const follows = [OTHER_TEAM, `${OTHER_TEAM}-again`].map((topic) =>
      begin(second, `follow ${topic}`, () => two.follow([topic])),
    )
    const [earlier, later] = await Promise.all(follows)
    answers[0]?.resolve(undefined)
    await scheduler.settle()
    const taken = two.topics().includes(TEAM)
    const left = await begin(first, "unfollow", () => one.unfollow([TEAM]))
    answers[1]?.resolve(undefined)
    await left()
    await earlier?.()
    await later?.()
    for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, second, first)
    expect({
      taken,
      row: isOnRow(TEAM),
      followed: [one, two].map((session) => session.topics().includes(TEAM)),
    }).toEqual({ taken: true, row: false, followed: [false, false] })
  })

  test.each([
    ["this process", "the other one"],
    ["the other process", "this one"],
  ] as const)(
    "a topic that %s left and %s then follows again stays for both",
    async (leaves, _follows) => {
      const world = await twoProcesses({ isFollowedFirst: true })
      const { scheduler, first, one, second, two, pass, isOnRow } = world
      const [leaving, left, following, followed] =
        leaves === "this process" ? [second, two, first, one] : [first, one, second, two]
      await acted(scheduler, leaving, "unfollow", () => left.unfollow([TEAM]))
      await acted(scheduler, following, "follow-again", () => followed.follow([TEAM]))
      await acted(scheduler, leaving, "follow-other", () => left.follow([OTHER_TEAM]))
      for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, second, first)
      expect({
        row: isOnRow(TEAM),
        followed: [one, two].map((session) => session.topics().includes(TEAM)),
      }).toEqual({ row: true, followed: [true, true] })
    },
  )

  test("a read of the saved list from before a switch gives the next session nothing", async () => {
    const world = await twoProcesses()
    const { scheduler, stateDirectory, second, two, pass, follow, holdReads, saved } = world
    await follow(TEAM)
    const release = holdReads()
    await pass(HEARTBEAT_MS, second)
    await acted(scheduler, second, "clear", () => second.handOff(stateDirectory, "ses_next"))
    for (let waited = 0; waited < 200 && second.session() !== "ses_next"; waited += 1) {
      await pass(1_000, second)
    }
    release()
    await scheduler.settle()
    await acted(scheduler, second, "follow", () => two.follow([OTHER_TEAM]))
    expect({
      session: second.session(),
      followed: two.topics().includes(TEAM),
      saved: saved("ses_next").state?.topics,
    }).toEqual({ session: "ses_next", followed: false, saved: [OTHER_TEAM] })
  })

  const repeated = {
    of: "a topic that is followed already",
    says: "that it is not saved",
    topic: TEAM,
    named: { added: [], already: [TEAM], warnings: [FOLLOW_NOT_SAVED] },
  }
  test.each([
    { ...repeated, since: "before it", isAskedFirst: false },
    { ...repeated, since: "the listener was asked", isAskedFirst: true },
    {
      of: "a new topic",
      says: "nothing of that",
      topic: OTHER_TEAM,
      named: { added: [OTHER_TEAM], already: [], warnings: [] },
      since: "the listener was asked",
      isAskedFirst: true,
    },
  ])(
    "a follow of $of says $says where the saved list cannot be read since $since",
    async ({ topic, named, isAskedFirst }) => {
      const { scheduler, listener, second, two, fail } = await twoProcesses({
        isFollowedFirst: true,
      })
      const asksOfSecond = () =>
        listener.log().filter(({ process, op }) => process === "p2" && op === "subscribe").length
      const before = asksOfSecond()
      fail(async (...read) =>
        isAskedFirst && asksOfSecond() === before ? undefined : await unreadable(...read),
      )
      const answer = await acted(scheduler, second, "follow", () => two.follow([topic]))
      expect(asksOfSecond()).toBeGreaterThan(before)
      expect(answer).toEqual({ ...named, refused: [] })
    },
  )

  test("a follow names no topic, and says why, where the session changes after the listener has answered", async () => {
    const world = await twoProcesses({ isFollowedFirst: true })
    const { scheduler, stateDirectory, listener, second, two, pass, holdReads } = world
    const asked = listener.holdNext(
      ({ process, op }) => process === "p2" && op === "subscribe",
      "after-apply",
    )
    const { pending } = await act(scheduler, second, "follow", () => two.follow([TEAM]))
    await asked.reached
    const release = holdReads(second)
    asked.release()
    await scheduler.settle()
    await acted(scheduler, second, "clear", () => second.handOff(stateDirectory, "ses_next"))
    for (let waited = 0; waited < 200 && second.session() !== "ses_next"; waited += 1) {
      await pass(1_000, second)
    }
    release()
    expect(await scheduler.settled("the follow", pending)).toEqual({
      added: [],
      already: [],
      refused: [],
      warnings: [],
      registration_error: "the session changed while this subscribe was under way",
    })
  })
})

describe("the saved time of a topic that two live processes of a session follow", () => {
  const savedTime = ({ saved }: Pick<Awaited<ReturnType<typeof twoProcesses>>, "saved">) =>
    saved(SESSION).position?.follows[TEAM]

  test.each([
    ["the other process follows the topic too", { takesOver: false, follows: true, leaves: false }],
    [
      "the other process follows the topic too and the first one left another",
      { takesOver: false, follows: true, leaves: true },
    ],
    [
      "the other process takes the topic over from the list",
      { takesOver: true, follows: false, leaves: false },
    ],
    [
      "the other process takes the topic over and then follows it too",
      { takesOver: true, follows: true, leaves: false },
    ],
  ])(
    "it stays where %s, and a message from before that is shown there and at the next start",
    async (_what, { takesOver, follows, leaves }) => {
      const world = await twoProcesses()
      const { scheduler, first, one, second, two, notifier, start, open, kill, ...rest } = world
      const { pass, follow, bring } = rest
      if (leaves) {
        await follow(ISSUE)
        await pass(HEARTBEAT_MS, second)
      }
      await follow(TEAM)
      const atFollow = savedTime(world)
      if (leaves) await acted(scheduler, first, "unfollow", () => one.unfollow([ISSUE]))
      await scheduler.advance(10_000)
      const storedAt = second.process.now()
      await scheduler.advance(10_000)
      if (takesOver) await pass(HEARTBEAT_MS, second)
      if (follows) await acted(scheduler, second, "follow", () => two.follow([TEAM]))
      await acted(scheduler, second, "follow-other", () => two.follow([OTHER_TEAM]))
      const afterwards = savedTime(world)
      kill(first)
      await bring(second, storedAt)
      kill(second)
      const third = start("p3", { offset: 3_000 })
      const next = new FakeNotifier()
      await open(third, next)
      await bring(third, storedAt, `${MAIL}-for-the-next-start`)
      expect({
        isSaved: atFollow !== undefined,
        afterwards,
        shown: [shownBy(notifier), shownBy(next)],
      }).toEqual({ isSaved: true, afterwards: atFollow, shown: [1, 1] })
    },
  )

  test("it stays where a process that moves to the session follows the topic too before its relay opens, and a message from before that is shown there", async () => {
    const { scheduler, stateDirectory, listener, first, start, kill, ...world } =
      await twoProcesses()
    const { pass, follow, bring } = world
    const third = start("p3", { offset: 3_000 })
    const notifier = new FakeNotifier()
    const handoffPid = third.pid
    const three = await started(scheduler, third, stateDirectory, "ses_elsewhere", {
      notifier,
      handoffPid,
    })
    const read = listener.holdNext(
      ({ process, op, session }) => process === "p3" && op === "read" && session === SESSION,
      "before-apply",
    )
    let isReading = false
    void read.reached.then(() => {
      isReading = true
    })
    await act(scheduler, third, "resume", () => third.handOff(stateDirectory, SESSION))
    for (let waited = 0; waited < 200 && !isReading; waited += 1) await pass(1_000, third)
    await follow(TEAM)
    await scheduler.advance(10_000)
    const storedAt = third.process.now()
    await scheduler.advance(10_000)
    const { pending } = await act(scheduler, third, "follow", () => three.follow([TEAM]))
    read.release()
    await scheduler.drive("p3's follow", pending, choicesOf("p3", "write"))
    kill(first)
    await bring(third, storedAt)
    expect({ session: third.session(), shown: shownBy(notifier) }).toEqual({
      session: SESSION,
      shown: 1,
    })
  })

  test("it is that of this process's own follow where the other process follows the topic too while this one reads the list, and a message from between the two is shown here", async () => {
    const world = await twoProcesses()
    const { scheduler, second, two, notifier, begin, follow, bring, holdReads } = world
    const before = second.process.now()
    await scheduler.advance(10_000)
    const release = holdReads(second)
    const followed = await begin(second, "follow", () => two.follow([TEAM]))
    await scheduler.advance(5_000)
    const storedAt = second.process.now()
    await scheduler.advance(5_000)
    await follow(TEAM)
    const saved = savedTime(world)
    release()
    await followed()
    await bring(second, storedAt)
    await bring(second, before, `${MAIL}-before`)
    expect({
      shown: [shownBy(notifier), shownBy(notifier, "-before")],
      isSavedTimeKept: savedTime(world) === saved,
    }).toEqual({ shown: [1, 0], isSavedTimeKept: true })
  })

  test("it is that of the later follow where one process left the topic in between, also after mail reached the other", async () => {
    const world = await twoProcesses({ isFollowedFirst: true })
    const { scheduler, first, one, second, follow, bring } = world
    const before = savedTime(world) ?? Number.NaN
    await scheduler.advance(4_000)
    await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    await scheduler.advance(4_000)
    await follow(TEAM)
    const again = savedTime(world) ?? Number.NaN
    await bring(second)
    expect({ moved: again - before >= 8_000, kept: savedTime(world) === again }).toEqual({
      moved: true,
      kept: true,
    })
  })

  const hasTime = (...[process, batch]: Parameters<WriteHold>): boolean =>
    process === "p1" &&
    batch.some(
      ({ kind, payload }) =>
        kind === "relay-position" && "follows" in payload && payload.follows?.[TEAM] !== undefined,
    )

  async function takenBeforeItsTime() {
    const world = await twoProcesses()
    const { scheduler, first, one, second, two, begin, pass, follow, holdWrites } = world
    await follow(OTHER_TEAM)
    const before = first.process.now()
    await scheduler.advance(20_000)
    const earlier = Promise.withResolvers<void>()
    const time = Promise.withResolvers<void>()
    holdWrites((process, batch) =>
      hasTime(process, batch) ? time.promise : process === "p1" ? earlier.promise : undefined,
    )
    const left = await begin(first, "unfollow", () => one.unfollow([OTHER_TEAM]))
    const askedAt = first.process.now()
    const followed = await begin(first, "follow", () => one.follow([TEAM]))
    await scheduler.advance(5_000)
    earlier.resolve()
    await left()
    await pass(HEARTBEAT_MS, second)
    await acted(scheduler, second, "follow-other", () => two.follow([OTHER_TEAM]))
    return {
      ...world,
      before,
      askedAt,
      async saveTime() {
        time.resolve()
        await followed()
      },
    }
  }

  test("it is that of the follow where the other process took the topic over before it was saved, in both and at the next start", async () => {
    const world = await takenBeforeItsTime()
    const { first, second, two, notifier, firstNotifier, before, askedAt } = world
    const { scheduler, start, open, kill, bring, pass } = world
    const taken = { followed: two.topics().includes(TEAM), time: savedTime(world) }
    await bring(second, before, `${MAIL}-before`)
    await world.saveTime()
    const atSave = savedTime(world)
    await bring(second, second.process.now(), `${MAIL}-after`)
    const afterMail = savedTime(world)
    const between = askedAt + 1_000
    await bring(second, between, `${MAIL}-between-in-second`)
    await bring(first, between, `${MAIL}-between-in-first`)
    await pass(HEARTBEAT_MS, second)
    const afterwards = savedTime(world)
    kill(first)
    await scheduler.settle()
    kill(second)
    const third = start("p3", { offset: 3_000 })
    const next = new FakeNotifier()
    await open(third, next)
    await bring(third, between, `${MAIL}-between-in-third`)
    await bring(third, before, `${MAIL}-before-in-third`)
    expect({
      taken,
      times: [atSave, afterMail, afterwards, savedTime(world)],
      shown: {
        before: shownBy(notifier, "-before"),
        after: shownBy(notifier, "-after"),
        between: [
          shownBy(notifier, "-between-in-second"),
          shownBy(firstNotifier, "-between-in-first"),
          shownBy(next, "-between-in-third"),
        ],
        beforeAtNextStart: shownBy(next, "-before"),
      },
    }).toEqual({
      taken: { followed: true, time: undefined },
      times: [askedAt, askedAt, askedAt, askedAt],
      shown: { before: 0, after: 1, between: [1, 1, 1], beforeAtNextStart: 0 },
    })
  })

  test("without one, since the process that followed the topic ended first, the topic stays and its new messages are shown, also at the next start", async () => {
    const world = await takenBeforeItsTime()
    const { first, second, notifier, start, open, kill, bring, pass } = world
    kill(first)
    await pass(HEARTBEAT_MS, second)
    await bring(second, second.process.now(), `${MAIL}-after`)
    const time = savedTime(world)
    kill(second)
    const third = start("p3", { offset: 3_000 })
    const next = new FakeNotifier()
    const three = await open(third, next)
    await bring(third, third.process.now(), `${MAIL}-after-start`)
    expect({
      time,
      followed: three.topics().includes(TEAM),
      shown: [shownBy(notifier, "-after"), shownBy(next, "-after-start")],
    }).toEqual({ time: undefined, followed: true, shown: [1, 1] })
  })
})

describe("a message on a topic that only the other live process of the session was asked for", () => {
  test.each([
    ["has read the saved list since the follow", true],
    ["has not read the saved list since the follow", false],
  ])(
    "it is shown by a process that %s, where the first one saved it and ended before it was shown",
    async (_what, isRead) => {
      const { scheduler, first, second, notifier, kill, pass, follow, bring, answers } =
        await twoProcesses({ firstNotifier: new StuckNotifier() })
      await follow(TEAM)
      if (isRead) await pass(HEARTBEAT_MS, first, second)
      await bring(first)
      kill(first)
      await scheduler.settle()
      await bring(second)
      expect({ shown: shownBy(notifier), answers: answers(second) }).toEqual({
        shown: 1,
        answers: ["done"],
      })
    },
  )

  test("it waits while the saved list cannot be read, the person is told once, and it is shown when the list answers", async () => {
    const { second, notifier, pass, fail, follow, bring, answers } = await twoProcesses()
    await follow(TEAM)
    fail(unreadable)
    await bring(second)
    for (let step = 0; step < 36; step += 1) await pass(5_000, second)
    const notices = () =>
      notifier.notifications.filter(({ content }) => content.includes("Envoy inbound")).length
    const away = { answers: answers(second), shown: shownBy(notifier), notices: notices() }
    fail(undefined)
    for (let step = 0; step < 12; step += 1) await pass(5_000, second)
    expect({ away, back: { answers: answers(second), shown: shownBy(notifier) } }).toEqual({
      away: { answers: [], shown: 0, notices: 1 },
      back: { answers: ["done"], shown: 1 },
    })
  })

  test.each([
    ["stops", "refused:shutdown"],
    ["leaves the session", "refused:switch"],
  ] as const)(
    "it goes back to the listener where the process that waits for the saved list %s, and the next start shows it",
    async (how, refusal) => {
      const { scheduler, stateDirectory, first, second, two, notifier, ...world } =
        await twoProcesses()
      const { start, open, kill, pass, fail, follow, bring, answers } = world
      await follow(TEAM)
      kill(first)
      fail(unreadable)
      await bring(second)
      const waiting = answers(second)
      let hasLeft = false
      if (how === "stops") {
        const { pending } = await act(scheduler, second, "stop", () => two.shutdown())
        void pending.then(() => {
          hasLeft = true
        })
      } else {
        await acted(scheduler, second, "clear", () => second.handOff(stateDirectory, "ses_next"))
      }
      for (let waited = 0; waited < 200 && !hasLeft; waited += 1) {
        await pass(1_000, second)
        hasLeft ||= second.session() === "ses_next"
      }
      const left = { hasLeft, answers: answers(second), shown: shownBy(notifier) }
      fail(undefined)
      const third = start("p3", { offset: 3_000 })
      const next = new FakeNotifier()
      await open(third, next)
      await bring(third)
      expect({ waiting, left, next: { answers: answers(third), shown: shownBy(next) } }).toEqual({
        waiting: [],
        left: { hasLeft: true, answers: [refusal, "nak"], shown: 0 },
        next: { answers: ["done"], shown: 1 },
      })
    },
  )

  test("once the process that waits for the saved list has left the session, the message asks for no list of the next session", async () => {
    const { scheduler, stateDirectory, second, pass, reads, fail, follow, bring } =
      await twoProcesses()
    await follow(TEAM)
    fail(unreadable)
    await bring(second)
    await acted(scheduler, second, "clear", () => second.handOff(stateDirectory, "ses_next"))
    for (let waited = 0; waited < 200 && second.session() !== "ses_next"; waited += 1) {
      await pass(1_000, second)
    }
    reads.length = 0
    fail(undefined)
    for (let step = 0; step < 3; step += 1) await pass(5_000, second)
    expect({ session: second.session(), isAskedAgain: reads.includes(SESSION) }).toEqual({
      session: "ses_next",
      isAskedAgain: true,
    })
    expect(reads.filter((session) => session === "ses_next")).toEqual([])
  })

  test("it is answered unseen where the saved list answers again and does not hold its topic", async () => {
    const { second, notifier, pass, fail, bring, answers } = await twoProcesses()
    fail(unreadable)
    await bring(second)
    const away = answers(second)
    fail(undefined)
    for (let step = 0; step < 12; step += 1) await pass(5_000, second)
    expect({ away, back: answers(second), shown: shownBy(notifier) }).toEqual({
      away: [],
      back: ["done"],
      shown: 0,
    })
  })
})

describe("a topic that one process leaves and the other one is asked for", () => {
  type Saved = Parameters<WriteHold>[1]
  const isUnfollow = (batch: Saved) =>
    batch.some(
      ({ kind, payload }) =>
        kind === "follow-change" && JSON.stringify(payload).includes('"unfollowed"'),
    )
  const isReturn = (batch: Saved) =>
    batch.some(
      ({ kind, payload }) =>
        kind === "follow-change" && /"added":\{[^}]*"topics"/.test(JSON.stringify(payload)),
    )
  const isPosition = (batch: Saved) => batch.some(({ kind }) => kind === "relay-position")

  async function bothFollow() {
    const world = await twoProcesses({ isFollowedFirst: true })
    const { first, one, second, two, notifier, scheduler, pass, bring, isOnRow } = world
    await pass(HEARTBEAT_MS, first, second)
    return {
      ...world,
      async end(hasFirstEnded = false) {
        if (hasFirstEnded) await scheduler.kill(first.process)
        for (let beat = 0; beat < 2; beat += 1) {
          await pass(HEARTBEAT_MS, second, ...(hasFirstEnded ? [] : [first]))
        }
        return {
          row: isOnRow(TEAM),
          followed: (hasFirstEnded ? [two] : [one, two]).map((session) =>
            session.topics().includes(TEAM),
          ),
        }
      },
      async isShown(storedAt: number) {
        await bring(second, storedAt)
        return shownBy(notifier) > 0
      },
    }
  }

  test.each([
    ["after its line has its time", isUnfollow, false],
    ["after its line has its time, and its process then ends", isUnfollow, true],
    ["before its line is made, behind an earlier save", isPosition, false],
    [
      "before its line is made, behind an earlier save, and its process then ends",
      isPosition,
      true,
    ],
  ] as const)(
    "stays, with each message since that follow, where the save of the unsubscribe waits %s",
    async (_where, isHeld, hasEnded) => {
      const world = await bothFollow()
      const { scheduler, first, one, second, two, begin, holdWrites, end, isShown, saved } = world
      const landed = Promise.withResolvers<void>()
      const held: string[] = []
      holdWrites((process, batch) => {
        if (process !== "p1" || !(isHeld(batch) || held.length > 0)) return undefined
        held.push(...batch.map(({ kind }) => kind))
        return landed.promise
      })
      const left = await begin(first, "unfollow", () => one.unfollow([TEAM]))
      await scheduler.advance(5_000)
      const answer = await acted(scheduler, second, "follow", () => two.follow([TEAM]))
      await scheduler.advance(5_000)
      const storedAt = second.process.now()
      await scheduler.advance(5_000)
      const waiting = { held: [...held], saved: saved(SESSION).state?.topics }
      landed.resolve()
      await left()
      await scheduler.settle()
      expect({
        waiting,
        answer,
        landed: saved(SESSION).state?.topics,
        end: await end(hasEnded),
        shown: await isShown(storedAt),
      }).toEqual({
        waiting: {
          held: [isHeld === isPosition ? "relay-position" : "follow-change"],
          saved: [TEAM],
        },
        answer: { added: [], already: [TEAM], refused: [], warnings: [] },
        landed: [],
        end: { row: true, followed: hasEnded ? [true] : [true, true] },
        shown: true,
      })
    },
  )

  test.each([
    ["lives on", false],
    ["ends", true],
  ])(
    "stays where the follow came while its process could not read the saved list for a message that waited, and the one that left it %s",
    async (_what, hasEnded) => {
      const world = await bothFollow()
      const { scheduler, first, one, second, two, pass, fail, bring, end, saved } = world
      fail(async (_session, process) =>
        process === second.process.name ? await unreadable(SESSION, process) : undefined,
      )
      await bring(second, undefined, "waits")
      await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
      await scheduler.advance(5_000)
      const { already, warnings } = await acted(scheduler, second, "follow", () =>
        two.follow([TEAM]),
      )
      const left = saved(SESSION).state?.topics
      fail(undefined)
      await pass(1_000, second)
      expect({ left, already, warnings, end: await end(hasEnded) }).toEqual({
        left: [],
        already: [TEAM],
        warnings: [FOLLOW_NOT_SAVED],
        end: { row: true, followed: hasEnded ? [true] : [true, true] },
      })
    },
  )

  test.each([
    ["reached it before that", true],
    ["reaches it after that", false],
  ])(
    "stays with a message from between two follows that came while its process could not read the saved list, where the message %s",
    async (_when, isEarly) => {
      const world = await bothFollow()
      const { scheduler, first, one, second, two, notifier, pass, fail, bring, end } = world
      fail(async (_session, process) =>
        process === second.process.name ? await unreadable(SESSION, process) : undefined,
      )
      await bring(second, undefined, "waits")
      await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
      await scheduler.advance(5_000)
      await acted(scheduler, second, "follow", () => two.follow([TEAM]))
      await scheduler.advance(5_000)
      const storedAt = second.process.now()
      const reach = () => bring(second, storedAt, "between", 2)
      if (isEarly) await reach()
      await scheduler.advance(5_000)
      await acted(scheduler, second, "follow-again", () => two.follow([TEAM]))
      fail(undefined)
      await pass(1_000, second)
      const ended = await end()
      if (!isEarly) await reach()
      expect({ ended, shown: shownBy(notifier, "between") }).toEqual({
        ended: { row: true, followed: [true, true] },
        shown: 1,
      })
    },
  )

  test("stays with a message from before the unsubscribe where it was asked for while a read was open", async () => {
    const world = await bothFollow()
    const { scheduler, first, one, second, two, begin, pass, holdReads, end, isShown } = world
    const release = holdReads(second)
    await pass(HEARTBEAT_MS, second)
    const followed = await begin(second, "follow", () => two.follow([TEAM]))
    await scheduler.advance(5_000)
    const storedAt = second.process.now()
    await scheduler.advance(5_000)
    await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    release()
    await followed()
    expect({ end: await end(), shown: await isShown(storedAt) }).toEqual({
      end: { row: true, followed: [true, true] },
      shown: true,
    })
  })

  test.each([
    ["before the first stays", 0, true],
    ["between the two stays", 1, true],
    ["after the second ends", 2, false],
  ] as const)(
    "has the time of the last of two follows since the unsubscribe, which both came while its process read the saved list, so at the next start a topic with a removal from %s",
    async (_when, place, isKept) => {
      const world = await twoProcesses()
      const { scheduler, start, kill, open, first, one, second, two } = world
      const { begin, pass, holdReads, follow, isOnRow } = world
      await follow(ISSUE)
      await pass(HEARTBEAT_MS, second)
      await acted(scheduler, first, "unfollow", () => one.unfollow([ISSUE]))
      const release = holdReads(second)
      await pass(HEARTBEAT_MS, second)
      const removedAt: number[] = []
      const waitAndNote = async () => {
        await scheduler.advance(5_000)
        removedAt.push(second.process.now())
        await scheduler.advance(5_000)
      }
      await waitAndNote()
      const followed = await begin(second, "follow", () => two.follow([ISSUE]))
      await waitAndNote()
      const followedAgain = await begin(second, "follow-again", () => two.follow([ISSUE]))
      await waitAndNote()
      release()
      await followed()
      await followedAgain()
      await pass(HEARTBEAT_MS, first, second)
      kill(first)
      await scheduler.settle()
      kill(second)
      await scheduler.settle()
      const third = start("p3", { offset: 3_000 })
      const three = await open(third, new FakeNotifier())
      const atStart = three.topics().includes(ISSUE)
      dispatchRemoval(third, SESSION, "two-follows", removedAt[place] ?? 0, [ISSUE], 9)
      await takeFrame(scheduler, third)
      await scheduler.settle()
      expect({ atStart, row: isOnRow(ISSUE), followed: three.topics().includes(ISSUE) }).toEqual({
        atStart: true,
        row: isKept,
        followed: isKept,
      })
    },
  )

  test("brings back both topics that were followed again at two times, where the process ends once the first save of them is done", async () => {
    const world = await twoProcesses()
    const { scheduler, start, kill, open, first, one, second, two } = world
    const { begin, pass, holdWrites } = world
    await acted(scheduler, first, "follow-both", () => one.follow([TEAM, OTHER_TEAM]))
    await pass(HEARTBEAT_MS, first, second)
    await pass(HEARTBEAT_MS, first, second)
    const landed = Promise.withResolvers<void>()
    const left = Promise.withResolvers<void>()
    let saves = 0
    holdWrites((process, batch) => {
      if (process === "p1" && isUnfollow(batch)) return landed.promise
      if (process !== "p2" || !isReturn(batch)) return undefined
      saves += 1
      return saves > 1 ? left.promise : undefined
    })
    const ended = await begin(first, "unfollow", () => one.unfollow([TEAM, OTHER_TEAM]))
    await scheduler.advance(5_000)
    await acted(scheduler, second, "follow-first", () => two.follow([TEAM]))
    await scheduler.advance(5_000)
    await acted(scheduler, second, "follow-second", () => two.follow([OTHER_TEAM]))
    await scheduler.advance(5_000)
    landed.resolve()
    await ended()
    await pass(HEARTBEAT_MS, second)
    await pass(HEARTBEAT_MS, second)
    expect(saves).toBeGreaterThan(0)
    kill(second)
    await scheduler.settle()
    const third = start("p3", { offset: 2_000 })
    const three = await open(third, new FakeNotifier())
    await pass(HEARTBEAT_MS, third)
    const followed = [TEAM, OTHER_TEAM].map((topic) => three.topics().includes(topic))
    expect(followed).toEqual([true, true])
  })

  test("shows a message from between a follow and a later one of more, where an unsubscribe from before both is saved only after a restart", async () => {
    const world = await bothFollow()
    const { scheduler, start, kill, open, first, one, second, two } = world
    const { begin, pass, holdWrites, bring } = world
    const landed = Promise.withResolvers<void>()
    holdWrites((process, batch) =>
      process === "p1" && isUnfollow(batch) ? landed.promise : undefined,
    )
    const left = await begin(first, "unfollow", () => one.unfollow([TEAM]))
    await scheduler.advance(5_000)
    await acted(scheduler, second, "unfollow", () => two.unfollow([TEAM]))
    await scheduler.advance(5_000)
    await acted(scheduler, second, "follow", () => two.follow([TEAM]))
    await scheduler.advance(5_000)
    const storedAt = second.process.now()
    await scheduler.advance(5_000)
    await acted(scheduler, second, "follow-more", () => two.follow([`${TEAM}.>`]))
    kill(second)
    await scheduler.settle()
    const third = start("p3", { offset: 2_000 })
    const notifier = new FakeNotifier()
    const three = await open(third, notifier)
    landed.resolve()
    await left()
    await pass(HEARTBEAT_MS, third)
    await bring(third, storedAt)
    expect({ followed: three.topics().includes(TEAM), shown: shownBy(notifier) }).toEqual({
      followed: true,
      shown: 1,
    })
  })

  test("counts from the follow after its process's own unsubscribe where all came while that one read the saved list, so an older message that comes late is not shown", async () => {
    const world = await bothFollow()
    const { scheduler, first, one, second, two, begin, pass, holdReads, notifier, bring } = world
    await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    const release = holdReads(second)
    await scheduler.advance(5_000)
    const followed = await begin(second, "follow", () => two.follow([TEAM]))
    await scheduler.advance(5_000)
    const unfollowed = await begin(second, "unfollow", () => two.unfollow([TEAM]))
    await scheduler.advance(5_000)
    const storedAt = second.process.now()
    await scheduler.advance(5_000)
    const followedAgain = await begin(second, "follow-again", () => two.follow([TEAM]))
    release()
    await followed()
    await unfollowed()
    await followedAgain()
    await pass(HEARTBEAT_MS, first, second)
    await bring(second, storedAt, "older")
    await bring(second, undefined, "newer", 2)
    expect({
      followed: [one, two].map((session) => session.topics().includes(TEAM)),
      shown: ["older", "newer"].map((label) => shownBy(notifier, label)),
    }).toEqual({ followed: [true, true], shown: [0, 1] })
  })

  test.each(["was asked for it before that", "has it from its start"] as const)(
    "ends in both where the other one %s",
    async (what) => {
      const { scheduler, first, one, second, two, end } = await bothFollow()
      if (what === "was asked for it before that") {
        await acted(scheduler, second, "follow", () => two.follow([TEAM]))
      }
      await scheduler.advance(5_000)
      await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
      expect(await end()).toEqual({ row: false, followed: [false, false] })
    },
  )

  test("stays where it came after an unsubscribe that waited for an older save of its own list", async () => {
    const { scheduler, first, one, second, two, begin, holdWrites, end, saved } = await bothFollow()
    const landed = Promise.withResolvers<void>()
    holdWrites((process) => (process === "p1" ? landed.promise : undefined))
    const followed = await begin(first, "follow-other", () => one.follow([OTHER_TEAM]))
    await scheduler.advance(5_000)
    const left = await begin(first, "unfollow", () => one.unfollow([TEAM]))
    await scheduler.advance(5_000)
    const answer = await acted(scheduler, second, "follow", () => two.follow([TEAM]))
    await scheduler.advance(5_000)
    const before = saved(SESSION).state?.topics
    landed.resolve()
    await followed()
    await left()
    await scheduler.settle()
    expect({ before, answer, landed: saved(SESSION).state?.topics, end: await end() }).toEqual({
      before: [TEAM],
      answer: { added: [], already: [TEAM], refused: [], warnings: [] },
      landed: [OTHER_TEAM],
      end: { row: true, followed: [true, true] },
    })
    expect(saved(SESSION).state?.topics).toEqual([OTHER_TEAM, TEAM])
  })

  test("stays where a removal by Dispatch was asked for before it, and the other one's unsubscribe from before both is saved late", async () => {
    const { scheduler, first, one, second, two, begin, holdWrites, pass, follow, isOnRow } =
      await twoProcesses()
    await follow(ISSUE)
    await pass(HEARTBEAT_MS, first, second)
    await acted(scheduler, second, "follow", () => two.follow([ISSUE]))
    const landed = Promise.withResolvers<void>()
    holdWrites((process) => (process === "p1" ? landed.promise : undefined))
    const followed = await begin(first, "follow-other", () => one.follow([OTHER_TEAM]))
    await scheduler.advance(10_000)
    const left = await begin(first, "unfollow", () => one.unfollow([ISSUE]))
    await scheduler.advance(5_000)
    const removedAt = second.process.now()
    await scheduler.advance(5_000)
    await acted(scheduler, second, "follow-again", () => two.follow([ISSUE]))
    await scheduler.advance(10_000)
    landed.resolve()
    await followed()
    await left()
    await pass(HEARTBEAT_MS, second)
    await scheduler.inject(`${second.process.name}:removal`, async () =>
      dispatchRemoval(second, SESSION, "removed-late", removedAt, [ISSUE]),
    )
    await takeFrame(scheduler, second)
    await scheduler.settle()
    for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, first, second)
    expect({
      row: isOnRow(ISSUE),
      followed: [one, two].map((session) => session.topics().includes(ISSUE)),
    }).toEqual({ row: true, followed: [true, true] })
  })

  test("is answered as followed where the other process left the topic before it, and this one has not read that yet", async () => {
    const { scheduler, first, one, second, two, end } = await bothFollow()
    await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    await scheduler.advance(5_000)
    const answer = await acted(scheduler, second, "follow", () => two.follow([TEAM]))
    expect({ answer, end: await end() }).toEqual({
      answer: { added: [], already: [TEAM], refused: [], warnings: [] },
      end: { row: true, followed: [true, true] },
    })
  })

  test("is refused where the other process left the topic after it and before its answer", async () => {
    const { scheduler, first, one, second, two, begin, fail, end } = await bothFollow()
    const beforeItsRegistration = Promise.withResolvers<undefined>()
    let reads = 0
    fail(async (_session, process) => {
      if (process !== "p2") return undefined
      reads += 1
      return reads === 1 ? undefined : await beforeItsRegistration.promise
    })
    const followed = await begin(second, "follow", () => two.follow([TEAM]))
    await scheduler.advance(2_000)
    await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    beforeItsRegistration.resolve(undefined)
    expect({ answer: await followed(), end: await end() }).toEqual({
      answer: {
        added: [],
        already: [],
        refused: [{ topic: TEAM, reason: LEFT_ELSEWHERE }],
        warnings: [],
      },
      end: { row: false, followed: [false, false] },
    })
  })

  test.each(["before-apply", "after-apply"] as const)(
    "is refused where the other process left the topic while this one's registration was on its way (%s)",
    async (when) => {
      const { scheduler, listener, first, one, second, two, begin, end } = await bothFollow()
      const registers = listener.holdNext(
        ({ process, op }) => process === "p2" && op === "subscribe",
        when,
      )
      const followed = await begin(second, "follow", () => two.follow([TEAM]))
      await registers.reached
      await scheduler.advance(1_500)
      await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
      registers.release()
      expect({ answer: await followed(), end: await end() }).toEqual({
        answer: {
          added: [],
          already: [],
          refused: [{ topic: TEAM, reason: LEFT_ELSEWHERE }],
          warnings: [],
        },
        end: { row: false, followed: [false, false] },
      })
    },
  )

  test("ends in both where the line of the unsubscribe has the time of its writing, as an earlier plugin gives it", async () => {
    const { scheduler, first, one, second, two, begin, holdWrites, end } = await bothFollow()
    const landed = Promise.withResolvers<void>()
    holdWrites((process, batch) =>
      process !== "p1"
        ? undefined
        : landed.promise.then(() => {
            for (const record of batch) Object.assign(record, { recordedAt: first.process.now() })
          }),
    )
    const left = await begin(first, "unfollow", () => one.unfollow([TEAM]))
    await scheduler.advance(5_000)
    await acted(scheduler, second, "follow", () => two.follow([TEAM]))
    await scheduler.advance(5_000)
    landed.resolve()
    await left()
    expect(await end()).toEqual({ row: false, followed: [false, false] })
  })

  test("is not followed again by a process that was asked for it, moved away and comes back", async () => {
    const world = await bothFollow()
    const { scheduler, stateDirectory, first, one, second, two, pass, end } = world
    await acted(scheduler, second, "follow", () => two.follow([TEAM]))
    const move = async (session: string) => {
      await acted(scheduler, second, `to ${session}`, () => second.handOff(stateDirectory, session))
      for (let waited = 0; waited < 200 && second.session() !== session; waited += 1) {
        await pass(1_000, second)
      }
    }
    await move("ses_next")
    await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    await move(SESSION)
    expect({ session: second.session(), end: await end() }).toEqual({
      session: SESSION,
      end: { row: false, followed: [false, false] },
    })
  })
})

describe("a start after envoy-agent, which saves its whole new list while another process follows a topic", () => {
  async function startAfterEnvoyAgent(
    leaving: readonly string[] = [],
    rowIsRead: "before-apply" | "after-apply" = "before-apply",
  ) {
    const world = await twoProcesses()
    const { scheduler, stateDirectory, listener, start, kill, first, one, second, pass } = world
    const { begin, follow, bring, firstNotifier, isOnRow, saved } = world
    await follow(OTHER_TEAM)
    kill(second)
    await scheduler.advance(5_000)
    const askedFile = join(stateDirectory, "envoy-asked.json")
    writeFileSync(askedFile, JSON.stringify({ session: SESSION, topics: [], leaving }))
    const third = start("p3", { offset: 3_000 })
    const reads = listener.holdNext(
      ({ process, op }) => process === "p3" && op === "read",
      rowIsRead,
    )
    let askedAt = 0
    let datedAt = 0
    return {
      ...world,
      third,
      dateFile() {
        datedAt = first.process.now()
        utimesSync(askedFile, datedAt / 1_000, datedAt / 1_000)
      },
      readAsOlderPlugin() {
        const { state, position } = saved(SESSION)
        return () => {
          const line = world.records(SESSION).findLast(({ kind }) => kind === "follow-change")
          if (line?.kind !== "follow-change") throw new Error("no follow is saved")
          const list = { ...state, topics: state?.topics ?? [], since: position?.follows }
          const payload = { operation: "replace", takenFrom: `older@${datedAt}000000`, ...list }
          const recordedAt = third.process.now()
          world
            .records(SESSION)
            .push({ ...line, id: "older-list", recordedAt, payload } as typeof line)
          writeFileSync(askedFile, JSON.stringify({ session: SESSION, taken_over: true }))
          return list
        }
      },
      ask() {
        askedAt = first.process.now()
        return begin(first, "follow-team", () => one.follow([TEAM]))
      },
      async reachRow() {
        const { pending } = await act(scheduler, third, "start", () =>
          third.start(stateDirectory, SESSION, { notifier: new FakeNotifier(), askedFile }),
        )
        await reads.reached
        return async () => {
          await scheduler.advance(5_000)
          reads.release()
          const three = await scheduler.drive("p3's start", pending, choicesOf("p3", "write"))
          await scheduler.settle()
          return three
        }
      },
      async end(three: Awaited<ReturnType<ClaudeProcess["start"]>>) {
        const storedAt = first.process.now()
        for (let beat = 0; beat < 2; beat += 1) await pass(HEARTBEAT_MS, first, third)
        await bring(first, storedAt)
        const since = saved(SESSION).position?.follows[TEAM]
        return {
          row: isOnRow(TEAM),
          followed: [one, three].map((session) => session.topics().includes(TEAM)),
          shown: shownBy(firstNotifier) > 0,
          hasOwnTime: since === askedAt,
        }
      },
    }
  }

  const STAYS = { row: true, followed: [true, true], shown: true, hasOwnTime: true }
  const ENDS = { row: false, followed: [false, false], shown: false, hasOwnTime: false }

  test("leaves the topic in both where the other process was asked for it after the start read the saved list", async () => {
    const { ask, reachRow, end, saved } = await startAfterEnvoyAgent()
    const answerRow = await reachRow()
    await (await ask())()
    const three = await answerRow()
    expect(saved(SESSION).state?.topics).toEqual([OTHER_TEAM, TEAM])
    expect(await end(three)).toEqual(STAYS)
  })

  test.each([
    ["after the start read the saved list", false, []],
    ["before that, and the listener's row does not hold it yet", true, []],
    ["before that, and after the agent left it through envoy-agent", true, [TEAM]],
  ])(
    "keeps the topic for this start and the next one where the other process was asked for it %s, and ends at once",
    async (_when, isLate, leaving) => {
      const world = await startAfterEnvoyAgent(leaving)
      const { scheduler, listener, first, third, ask, dateFile, reachRow } = world
      const { start, open, kill, pass, records, isOnRow } = world
      dateFile()
      await scheduler.advance(5_000)
      const registers = isLate
        ? listener.holdNext(
            ({ process, op }) => process === "p1" && op === "subscribe",
            "before-apply",
          )
        : undefined
      const early = isLate ? await ask() : undefined
      await registers?.reached
      const answerRow = await reachRow()
      if (!isLate) await (await ask())()
      const three = await answerRow()
      const made = records(SESSION).find(
        ({ kind, payload }) =>
          kind === "follow-change" && "takenFrom" in payload && payload.takenFrom !== undefined,
      )
      expect(made?.payload).toMatchObject({ topics: [OTHER_TEAM, TEAM], unfollowed: [] })
      registers?.release()
      await early?.()
      kill(first)
      await pass(HEARTBEAT_MS, third)
      const held = { row: isOnRow(TEAM), followed: three.topics().includes(TEAM) }
      kill(third)
      const four = await open(start("p4", { offset: 4_000 }), new FakeNotifier())
      expect({ held, next: four.topics().includes(TEAM) }).toEqual({
        held: { row: true, followed: true },
        next: true,
      })
    },
  )

  test("ends the topic in both where the other process left it after the start read the saved list and the listener's row", async () => {
    const world = await startAfterEnvoyAgent([], "after-apply")
    const { scheduler, first, one, ask, reachRow, end, saved } = world
    await (await ask())()
    await scheduler.advance(5_000)
    const answerRow = await reachRow()
    await acted(scheduler, first, "unfollow", () => one.unfollow([TEAM]))
    const three = await answerRow()
    expect(saved(SESSION).state?.topics).toEqual([OTHER_TEAM])
    expect(await end(three)).toEqual(ENDS)
  })

  test("leaves the topic in both where it was saved before that, and the listener's row does not hold it yet", async () => {
    const { ask, reachRow, end, listener, saved } = await startAfterEnvoyAgent()
    const registers = listener.holdNext(
      ({ process, op }) => process === "p1" && op === "subscribe",
      "before-apply",
    )
    const followed = await ask()
    await registers.reached
    expect(saved(SESSION).state?.topics).toEqual([OTHER_TEAM, TEAM])
    const three = await (await reachRow())()
    registers.release()
    await followed()
    expect(saved(SESSION).state?.topics).toEqual([OTHER_TEAM, TEAM])
    expect(await end(three)).toEqual(STAYS)
  })

  test("leaves the topic in both, with each message since its follow, where the running process has it from one that ended", async () => {
    const world = await startAfterEnvoyAgent()
    const { scheduler, first, start, open, kill, pass, reachRow, end, saved, bring } = world
    const fourth = start("p4", { offset: 4_000 })
    const four = await open(fourth, new FakeNotifier())
    const storedAt = fourth.process.now() + 1_000
    await acted(scheduler, fourth, "follow", () => four.follow([TEAM]))
    await pass(HEARTBEAT_MS, first)
    const since = saved(SESSION).position?.follows[TEAM]
    await acted(scheduler, fourth, "take off the row", () =>
      fourth.client.unsubscribe({ sessionID: SESSION, topics: [TEAM] }),
    )
    kill(fourth)
    const three = await (await reachRow())()
    await pass(HEARTBEAT_MS, first)
    await bring(first, storedAt, "since-the-follow")
    expect({
      ...(await end(three)),
      hasOwnTime: saved(SESSION).position?.follows[TEAM] === since,
      shown: shownBy(world.firstNotifier, "since-the-follow"),
    }).toEqual({ ...STAYS, shown: 1 })
  })

  test("leaves the topic in the running process, back on the listener's row and with its messages, where the row lacked it and the saved list has the time of a lost role for it", async () => {
    const world = await startAfterEnvoyAgent()
    const { scheduler, first, one, third, ask, reachRow, pass, records, saved } = world
    await (await ask())()
    const position = records(SESSION).findLast(({ kind }) => kind === "relay-position")
    if (position?.kind !== "relay-position") throw new Error("no position is saved")
    await scheduler.advance(5_000)
    const lostAt = first.process.now()
    records(SESSION).push({
      ...position,
      id: `${position.id}-role-lost`,
      recordedAt: lostAt,
      payload: { ...position.payload, ended: { [TEAM]: lostAt } },
    })
    await acted(scheduler, first, "take off the row", () =>
      first.client.unsubscribe({ sessionID: SESSION, topics: [TEAM] }),
    )
    await (await reachRow())()
    const { state, position: made } = saved(SESSION)
    expect({ topics: state?.topics, ended: made?.ended }).toEqual({
      topics: [OTHER_TEAM],
      ended: { [TEAM]: lostAt },
    })
    const storedAt = first.process.now()
    await pass(HEARTBEAT_MS, third, first)
    await world.bring(first, storedAt)
    expect({
      row: world.isOnRow(TEAM),
      followed: one.topics().includes(TEAM),
      shown: shownBy(world.firstNotifier),
    }).toEqual({ row: true, followed: true, shown: 1 })
  })

  test("leaves the topic in the running process, with its messages, where that one was asked for it again after an older plugin read the list, and the new list that the older one then saves copies its older unsubscribe, which the listener refused", async () => {
    const world = await startAfterEnvoyAgent()
    const {
      scheduler,
      listener,
      first,
      one,
      third,
      ask,
      dateFile,
      readAsOlderPlugin,
      reachRow,
      pass,
    } = world
    await (await ask())()
    await scheduler.advance(5_000)
    const refused = listener.holdNext(
      ({ process, op }) => process === "p1" && op === "unsubscribe",
      "before-apply",
    )
    const unfollowed = await world.begin(first, "unfollow", () => one.unfollow([TEAM]))
    await refused.reached
    refused.fail(400)
    await unfollowed()
    await scheduler.advance(5_000)
    dateFile()
    await scheduler.advance(5_000)
    const saveList = readAsOlderPlugin()
    await acted(scheduler, first, "follow-again", () => one.follow([TEAM]))
    expect(saveList()).toMatchObject({ topics: [OTHER_TEAM], unfollowed: [TEAM] })
    await (await reachRow())()
    const storedAt = first.process.now()
    await pass(HEARTBEAT_MS, third, first)
    await world.bring(first, storedAt)
    expect({
      row: world.isOnRow(TEAM),
      followed: one.topics().includes(TEAM),
      shown: shownBy(world.firstNotifier),
    }).toEqual({ row: true, followed: true, shown: 1 })
  })

  test.each([
    ["ends the topic in both where the agent left it there after", true, ENDS],
    ["leaves the topic in both where the agent left it there before", false, STAYS],
  ])(
    "%s the other process was asked for it, and the start comes after both",
    async (_what, isAskedBefore, ends) => {
      const { scheduler, ask, dateFile, reachRow, end } = await startAfterEnvoyAgent([TEAM])
      if (isAskedBefore) await (await ask())()
      await scheduler.advance(5_000)
      dateFile()
      await scheduler.advance(5_000)
      if (!isAskedBefore) await (await ask())()
      await scheduler.advance(5_000)
      const three = await (await reachRow())()
      expect(await end(three)).toEqual(ends)
    },
  )

  test.each([
    ["ends the topic in both where the agent left it there after", true, ENDS],
    ["leaves the topic in both where the agent left it there before", false, STAYS],
  ])("%s the other process was asked for it", async (_what, isAskedBefore, ends) => {
    const { ask, reachRow, end } = await startAfterEnvoyAgent([TEAM])
    if (isAskedBefore) await (await ask())()
    const three = await (await reachRow())()
    if (!isAskedBefore) await (await ask())()
    expect(await end(three)).toEqual(ends)
  })
})

describe("a removal by Dispatch that comes late, while the other process is asked for the topic", () => {
  async function removedLate(
    wasAskedFirst: boolean,
    reaches: "the first one" | "both",
    hasFirstEnded: boolean,
  ) {
    const world = await twoProcesses()
    const { scheduler, first, one, second, two, pass, follow, isOnRow } = world
    await follow(ISSUE)
    await pass(HEARTBEAT_MS, first, second)
    const ask = () => acted(scheduler, second, "follow", () => two.follow([ISSUE]))
    if (wasAskedFirst) await ask()
    await scheduler.advance(10_000)
    const removedAt = first.process.now()
    await scheduler.advance(10_000)
    if (!wasAskedFirst) await ask()
    await scheduler.advance(10_000)
    for (const claude of reaches === "both" ? [first, second] : [first]) {
      await scheduler.inject(`${claude.process.name}:removal`, async () =>
        dispatchRemoval(claude, SESSION, "removed-late", removedAt, [ISSUE]),
      )
      await takeFrame(scheduler, claude)
      await scheduler.settle()
    }
    if (hasFirstEnded) await scheduler.kill(first.process)
    for (let beat = 0; beat < 2; beat += 1) {
      await pass(HEARTBEAT_MS, second, ...(hasFirstEnded ? [] : [first]))
    }
    return {
      row: isOnRow(ISSUE),
      followed: (hasFirstEnded ? [two] : [one, two]).map((session) =>
        session.topics().includes(ISSUE),
      ),
    }
  }

  test.each([
    ["lives on", false],
    ["then ends", true],
  ])(
    "stays where it was asked for after the removal, which reaches only the first one, and that one %s",
    async (_what, hasFirstEnded) => {
      expect(await removedLate(false, "the first one", hasFirstEnded)).toEqual({
        row: true,
        followed: hasFirstEnded ? [true] : [true, true],
      })
    },
  )

  test("a known loss: ends in both where it was asked for after the removal, which reaches the first one and then the other", async () => {
    expect(await removedLate(false, "both", false)).toEqual({
      row: false,
      followed: [false, false],
    })
  })

  test.each(["the first one", "both"] as const)(
    "ends in both where it was asked for before the removal, which reaches %s",
    async (reaches) => {
      expect(await removedLate(true, reaches, false)).toEqual({
        row: false,
        followed: [false, false],
      })
    },
  )
})

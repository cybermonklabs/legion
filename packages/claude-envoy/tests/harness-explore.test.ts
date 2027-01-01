import { describe, expect, test } from "bun:test"
import {
  type ActOutcome,
  type ExploreRun,
  explore,
  judge,
  type Kept,
  type MailView,
  playSteps,
  recordStep,
  removable,
  type ScheduleEntry,
  savedLists,
  type Taking,
  type TakingCall,
  takenRemovals,
  topicIdentity,
  unsettled,
} from "@legion/envoy-client/test/harness-invariants"
import {
  mockScheduledFileSystem,
  mockScheduledFileWatch,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler"
import { type Arrival, createListenerModel } from "@legion/envoy-client/test/listener-model"
import { expandSubscriptionTopics } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import type { ChannelSession } from "../src/envoy-channel-server"
import { FakeNotifier, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  acted,
  type ClaudeProcess,
  type ClaudeProduct,
  choicesOf,
  dispatchRemoval,
  mail,
  started as startedSession,
  takeFrame,
  takeHandoffPoll,
  useScheduledClaude,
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

const EXPLORE = { depth: 2, samples: 60, length: 6, seed: 0x15266 } as const

const EXPLORE_GUARD_MS = 800_000

const OUTAGE_STEPS = 50

const HEARTBEAT_MS = 60_000

const DRAIN_MS = 2 * HEARTBEAT_MS + 1

const HANDOFF_POLL_MS = 250

const MOST_LIVE = 2

const MOST_STARTED = 3

const STALE_BY_MS = 10 * 60_000

const LAG_MS = 1_500

const TEAM = "notifications.team.claude-explore"

const ISSUE_KEY = "INFRA-13"

const ISSUE = `notifications.dispatch.issue.${ISSUE_KEY}.>`

const TOPICS = {
  team: TEAM,
  issue: ISSUE,
  twin: `notifications.dispatch.issue.INFRA.${ISSUE_KEY}.>`,
  base: `notifications.dispatch.issue.${ISSUE_KEY}`,
  github: "notifications.github.acme.widgets.issue.94.>",
} as const

type Act = Extract<ScheduleEntry, { readonly kind: "follow" | "unfollow" }>

type Host = {
  readonly claude: ClaudeProcess
  readonly session: ChannelSession
  readonly notifier: FakeNotifier
  readonly handoff: boolean
}

const HEARTBEAT_THAT_TAKES: readonly TakingCall[] = [
  { op: "subscribe", hasTopic: false },
  { op: "read", hasTopic: true },
  { op: "unsubscribe", hasTopic: true },
]

function isTakenByAnothersHeartbeat({ invariant, takings }: Kept): boolean {
  return (
    invariant === "followed-survives" &&
    takings.length > 0 &&
    takings.every(
      ({ process, follower, ranAtFollow, runsAtEnd, standing, followerNamesIt, calls }) =>
        process !== follower &&
        ranAtFollow &&
        runsAtEnd &&
        (standing === undefined || standing === "removed") &&
        followerNamesIt !== false &&
        Bun.deepEquals(calls, HEARTBEAT_THAT_TAKES),
    )
  )
}

const SCHEDULER_CHOICE = /^(call|frame|timer|advance|lag|kill):/

async function unfollowed(
  session: ChannelSession,
  topic: string,
  topics: readonly string[],
): Promise<ActOutcome> {
  const identities = topics.map(topicIdentity)
  const followed = session.topics().some((each) => identities.includes(topicIdentity(each)))
  const { removed, registration_error: error } = await session.unfollow([topic])
  if (!followed || !removed.some((each) => identities.includes(topicIdentity(each))))
    return "failed"
  return error === undefined ? "removed" : "owed"
}

function openRun(run: number): ExploreRun {
  const sessionID = `ses_claude_explore_${run}`
  const stateDirectory = scratchState()
  const model = createListenerModel()
  const { scheduler, start, records, saved } = scheduledClaude(model, {
    seed: EXPLORE.seed,
    product,
  })
  const schedule: ScheduleEntry[] = []
  const hosts = new Map<string, Host>()
  const held = new Set<string>()
  const lost = new Set<string>()
  const reads = new Set<string>()
  const failing = new Set<string>()
  const stopping = new Set<string>()
  const frames: MailView["frames"][number][] = []
  const cards: MailView["cards"][number][] = []
  let started = 0
  let steps = 0
  let relayed = 0
  scheduler.hold(
    ({ process, op }) =>
      (op === "subscribe" || op === "unsubscribe") &&
      (held.delete(process) || failing.has(process)),
    "before-apply",
  )
  scheduler.hold(({ process, op }) => op === "unsubscribe" && lost.delete(process), "after-apply")
  scheduler.hold(({ process, op }) => op === "read" && reads.delete(process), "before-apply")

  const live = () =>
    [...hosts.values()].filter(
      ({ claude }) => claude.process.alive() && !stopping.has(claude.process.name),
    )

  const inject = async (
    { claude: { process } }: Pick<Host, "claude">,
    what: string,
    work: () => Promise<unknown>,
  ): Promise<void> => {
    steps += 1
    await scheduler.inject(`${process.name}:${what}#${steps}`, () => process.run(work))
  }

  const takeFrame = async ({ claude }: Host): Promise<void> => {
    const frame = scheduler.choices().find(choicesOf(claude.process.name, "frame"))
    if (frame !== undefined) await scheduler.take(frame.id)
  }

  const showCards = (): void => {
    for (const { eventID } of frames) {
      if (cards.some((card) => card.eventID === eventID)) continue
      const shown = [...hosts.values()].some(({ notifier }) =>
        notifier.notifications.some(({ content }) => content.includes(eventID)),
      )
      if (shown) cards.push({ eventID, after: schedule.length })
    }
  }

  const startProcess = async (handoff: boolean): Promise<void> => {
    started += 1
    const name = `p${started}`
    const claude = start(name, { offset: started * 1_000 })
    const found = saved(sessionID).state ?? { topics: [] }
    const notifier = new FakeNotifier()
    const openSession = async () => {
      const session = await claude.start(stateDirectory, sessionID, {
        notifier,
        ...(handoff ? { handoffPid: claude.pid } : {}),
      })
      hosts.set(name, { claude, session, notifier, handoff })
    }
    await inject({ claude }, "start", () =>
      recordStep(
        schedule,
        (outcome) => ({ kind: "start", process: name, outcome, saved: found }),
        openSession(),
      ),
    )
  }

  const act = async (
    host: Host,
    kind: "follow" | "unfollow",
    topic: string,
    mode: string | undefined,
  ): Promise<void> => {
    const { process } = host.claude
    const { name } = process
    const topics = expandSubscriptionTopics([topic])
    const entry: Act = {
      kind,
      process: name,
      session: host.claude.session(),
      saves: savedLists(records(sessionID)).length,
      taken: takenRemovals(records(sessionID)),
      topics,
      named: [topic],
      at: process.now(),
      calls: model.log().length,
      outcome: "pending",
    }
    const at = schedule.push(entry) - 1
    const settle = (outcome: ActOutcome) => {
      schedule[at] = { ...entry, outcome, entriesAtEnd: schedule.length }
    }
    if (mode === "hold" || mode === "fail") held.add(name)
    if (mode === "lost") lost.add(name)
    await inject(host, `${kind}:${topic}`, () =>
      (kind === "follow"
        ? host.session.follow([topic]).then(() => "followed" as const)
        : unfollowed(host.session, topic, topics)
      ).then(settle, () => settle("failed")),
    )
    held.delete(name)
    lost.delete(name)
    if (mode !== "fail") return
    failing.add(name)
    try {
      for (let step = 0; step < OUTAGE_STEPS && schedule[at] === entry; step += 1) {
        const choices = scheduler.choices().filter((choice) => choice.process === name)
        const next =
          choices.find(({ id }) => id.startsWith("call:") && id.endsWith(":fail")) ??
          choices.find(({ kind }) => kind === "timer") ??
          scheduler.choices().find(({ kind }) => kind === "advance")
        if (next === undefined) break
        await scheduler.take(next.id)
      }
    } finally {
      failing.delete(name)
    }
  }

  const removal = async (host: Host, stale: boolean): Promise<void> => {
    const { process } = host.claude
    const storedAt = process.now() - (stale ? STALE_BY_MS : 0)
    relayed += 1
    const seq = relayed
    const eventId = `removal-${run}-${seq}`
    schedule.push({
      kind: "removal",
      process: process.name,
      session: sessionID,
      saves: savedLists(records(sessionID)).length,
      topics: removable(schedule, expandSubscriptionTopics([ISSUE]), storedAt, sessionID),
      message: { eventId, topics: expandSubscriptionTopics([ISSUE]), storedAt },
      named: [ISSUE],
      at: process.now(),
      calls: model.log().length,
    })
    await inject(host, "dispatch-removal", async () =>
      dispatchRemoval(host.claude, sessionID, eventId, storedAt, [ISSUE], seq),
    )
    await takeFrame(host)
  }

  const removalBetweenFollows = async (host: Host): Promise<void> => {
    await act(host, "follow", ISSUE, "hold")
    await removal(host, false)
    while (scheduler.choices().some(choicesOf(host.claude.process.name, "frame")))
      await takeFrame(host)
    await act(host, "follow", ISSUE, undefined)
  }

  const delivery = async (host: Host, old: boolean): Promise<void> => {
    relayed += 1
    const seq = relayed
    const eventID = `mail-${run}-${seq}`
    const storedAt = host.claude.process.now() - (old ? STALE_BY_MS : 0)
    frames.push({ eventID, topic: TEAM, storedAt })
    await inject(host, "mail", async () =>
      mail(host.claude, sessionID, eventID, seq, storedAt, TEAM),
    )
    await takeFrame(host)
    await scheduler.settle()
    showCards()
  }

  const visit = async (host: Host): Promise<void> => {
    const { process, handOff, adopts } = host.claude
    const thereAndBack = async () => {
      for (const next of [`${sessionID}_away`, sessionID]) {
        await handOff(stateDirectory, next)
        await adopts(next)
      }
    }
    await inject(host, "visit", () =>
      recordStep(
        schedule,
        (outcome) => ({
          kind: "visit",
          process: process.name,
          outcome,
          saved: saved(sessionID).state,
        }),
        thereAndBack(),
      ),
    )
    for (let poll = 0; poll < 2; poll += 1) {
      await scheduler.advance(HANDOFF_POLL_MS)
      await takeHandoffPoll(scheduler, host.claude)
    }
  }

  const stop = async (host: Host): Promise<void> => {
    const { name } = host.claude.process
    stopping.add(name)
    await inject(host, "stop", () =>
      recordStep(
        schedule,
        (outcome) => ({ kind: "stop", process: name, outcome, saved: saved(sessionID).state }),
        host.session.shutdown(),
      ),
    )
  }

  const acts = ({ claude, handoff }: Host): string[] => {
    const { name, offset } = claude.process
    return [
      ...Object.keys(TOPICS).flatMap((topic) => [
        `${name}:follow:${topic}`,
        `${name}:unfollow:${topic}`,
      ]),
      `${name}:follow:team:hold`,
      `${name}:unfollow:team:hold`,
      `${name}:unfollow:team:lost`,
      `${name}:unfollow:team:fail`,
      `${name}:dispatch-removal`,
      `${name}:dispatch-removal:stale`,
      `${name}:dispatch-removal:between-follows`,
      `${name}:mail`,
      `${name}:mail:old`,
      ...(handoff ? [`${name}:visit`] : []),
      `${name}:reconnect`,
      `${name}:hold-read`,
      `${name}:stop`,
      `lag:${name}:${offset() - LAG_MS}`,
    ]
  }

  return {
    options: () => [
      ...live().flatMap(acts),
      ...(live().length < MOST_LIVE && started < MOST_STARTED ? ["start", "start:handoff"] : []),
      ...scheduler
        .choices()
        .filter(({ kind }) => kind !== "event")
        .map(({ id }) => id),
    ],
    play: async (id) => {
      if (id === "start" || id === "start:handoff") return await startProcess(id !== "start")
      const [name = "", verb, topic, mode] = id.split(":")
      if (SCHEDULER_CHOICE.test(id)) {
        await scheduler.take(id)
        if (name === "kill" && verb !== undefined) {
          schedule.push({ kind: "crash", process: verb, saved: saved(sessionID).state })
        }
        return
      }
      const host = hosts.get(name)
      if (host === undefined) throw new Error(`${id} names no process of this run`)
      if (verb === "dispatch-removal") {
        if (topic === "between-follows") return await removalBetweenFollows(host)
        return await removal(host, topic === "stale")
      }
      if (verb === "mail") return await delivery(host, topic === "old")
      if (verb === "visit") return await visit(host)
      if (verb === "reconnect") {
        return await inject(host, "reconnect", async () => host.claude.status("reconnect"))
      }
      if (verb === "hold-read") {
        reads.add(name)
        return
      }
      if (verb === "stop") return await stop(host)
      await act(
        host,
        verb === "follow" ? "follow" : "unfollow",
        TOPICS[topic as keyof typeof TOPICS],
        mode,
      )
    },
    observe: async (drained) => {
      const quiet =
        unsettled(schedule).length === 0 &&
        !scheduler.choices().some(({ kind }) => kind === "call" || kind === "frame")
      showCards()
      const { state, position } = saved(sessionID)
      return {
        session: sessionID,
        schedule: [...schedule],
        log: model.log(),
        row: model.row(sessionID),
        hosts: quiet
          ? live().map(({ claude, session }) => ({
              process: claude.process.name,
              followed: session.topics(),
            }))
          : [],
        durable: { state, saves: savedLists(records(sessionID)), consumer: position },
        mail: { frames: [...frames], cards: [...cards] },
        quiet,
        drained,
      }
    },
    drain: () => scheduler.drain(DRAIN_MS),
    close: async () => scheduler.uninstall(),
  }
}

async function opening(run: number): Promise<ExploreRun> {
  const opened = openRun(run)
  for (const step of ["start", "p1:follow:team", "p1:follow:issue"]) await opened.play(step)
  return opened
}

function planted(
  run: ExploreRun,
  by: string,
  topic: string,
  ops: readonly Arrival["op"][],
): ExploreRun {
  const topics = expandSubscriptionTopics([topic])
  const taken = topics.map(topicIdentity)
  return {
    ...run,
    observe: async (drained) => {
      const seen = await run.observe(drained)
      const follow = seen.log.findLast(
        ({ op, topics: named }) =>
          op === "subscribe" && topics.every((each) => named.includes(each)),
      )
      if (!drained || follow === undefined || seen.row === undefined) return seen
      const calls = ops.map((op, at): Arrival => {
        const later = (at + 1) / (ops.length + 1)
        return {
          ...follow,
          index: follow.index + later,
          process: by,
          op,
          topics: op === "unsubscribe" ? topics : [],
          appliedAt: op === "read" ? undefined : (follow.appliedAt ?? 0) + later,
          body: op === "read" ? { topics } : undefined,
        }
      })
      return {
        ...seen,
        log: [...seen.log, ...calls].sort((one, other) => one.index - other.index),
        row: { topics: seen.row.topics.filter((each) => !taken.includes(topicIdentity(each))) },
      }
    },
  }
}

const ALPHABET: readonly (readonly string[])[] = [
  ["start"],
  ["start:handoff", "p2:visit"],
  ["p1:follow:twin"],
  ["p1:follow:base"],
  ["p1:follow:github"],
  ["p1:unfollow:github"],
  ["p1:follow:team:hold", "call:p1:"],
  ["p1:unfollow:team:hold", "call:p1:"],
  ["p1:unfollow:team:lost", "call:p1:"],
  ["p1:unfollow:team:fail"],
  ["p1:dispatch-removal"],
  ["p1:dispatch-removal:stale"],
  ["p1:dispatch-removal:between-follows"],
  ["p1:mail"],
  ["p1:mail:old"],
  ["p1:reconnect"],
  ["p1:hold-read", "p1:reconnect"],
  ["p1:stop"],
  ["lag:p1:", "p1:unfollow:team"],
  ["p1:unfollow:team", "kill:p1", "start"],
]

const FOLLOWED_AGAIN_ELSEWHERE: readonly string[] = [
  "start",
  "p1:unfollow:issue",
  "p2:follow:issue",
  "p1:stop",
  "start",
  "kill:p2",
]

describe("the explorer over Claude sessions in simulated processes", () => {
  test("every step that the explorer can take plays on the Claude host, and its schedule is judged", async () => {
    let runs = 0
    for (const steps of ALPHABET) await playSteps(await opening(++runs), steps)
    expect(runs).toBe(ALPHABET.length)
  })

  test.each([
    { wait: [], what: "at once may be ended by it", stays: false },
    { wait: ["advance:3000"], what: "3 s later stays", stays: true },
  ])(
    "a follow made while the message of an older removal still waits: one made $what",
    async ({ wait, stays }) => {
      const run = await opening(1)
      try {
        for (const step of ["p1:reconnect", "p1:dispatch-removal", ...wait, "p1:follow:issue"]) {
          await run.play(step)
        }
        await run.drain()
        const seen = await run.observe(true)
        expect({ stays: seen.row?.topics.includes(ISSUE), found: judge(seen) }).toEqual({
          stays,
          found: [],
        })
      } finally {
        await run.close()
      }
    },
  )

  test("a follow made while an older removal still waits may be ended by the next process, which takes the message", async () => {
    const steps = ["p1:reconnect", "p1:dispatch-removal", "p1:follow:issue", "kill:p1", "start"]
    expect(await playSteps(await opening(1), steps)).toEqual([])
  })

  test("a topic followed again in a second process stays followed after a third one starts and both have ended", async () => {
    expect(await playSteps(await opening(1), FOLLOWED_AGAIN_ELSEWHERE)).toEqual([])
  })

  test("both heartbeats of a process with a handoff file reach the listener during the drain, after a message was shown", async () => {
    const run = await opening(1)
    for (const step of ["p1:stop", "start:handoff", "p2:mail"]) await run.play(step)
    const { log, mail: shown } = await run.observe(false)
    const ended = await run.drain()
    const beats = (await run.observe(true)).log
      .slice(log.length)
      .filter(({ process, op }) => process === "p2" && op === "subscribe")
    expect({ shown: shown.cards.length, ended, beats: beats.length }).toEqual({
      shown: 1,
      ended: true,
      beats: 2,
    })
  })

  test("a message that a process has shown is answered at the relay, since the store finds its row", async () => {
    const { scheduler, start } = scheduledClaude(createListenerModel(), { seed: 71, product })
    const claude = start("p1")
    const sessionID = "ses_claude_shown_row"
    const session = await startedSession(scheduler, claude, scratchState(), sessionID)
    await acted(scheduler, claude, "follow", () => session.follow([TEAM]))
    await scheduler.inject("p1:mail", () =>
      mail(claude, sessionID, "shown-row", 1, claude.process.now(), TEAM),
    )
    await takeFrame(scheduler, claude)
    expect(claude.connection.repliesOn("_INBOX.shown-row")).toContain("done")
  })

  test.each([
    ["p1:dispatch-removal:between-follows"],
    ["p1:dispatch-removal:between-follows", "p1:unfollow:issue"],
    ["p1:dispatch-removal:between-follows", "p1:unfollow:base"],
    ["p1:dispatch-removal:between-follows", "p1:stop"],
    ["p1:reconnect", "p1:dispatch-removal:between-follows"],
    ["p1:follow:base", "p1:unfollow:issue"],
    ["p1:follow:base", "p1:unfollow:twin"],
    ["p1:follow:base", "p1:dispatch-removal"],
    ["p1:dispatch-removal", "p1:follow:issue"],
    ["p1:mail", "p1:dispatch-removal", "p1:follow:issue"],
    ["p1:mail", "p1:dispatch-removal:between-follows"],
    ["p1:follow:base", "p1:unfollow:base", "p1:unfollow:issue"],
  ])(
    "a removal beside or between follows is judged by what was asked for last: %s %s %s",
    async (...steps: readonly unknown[]) => {
      expect(
        await playSteps(
          await opening(1),
          steps.filter((step): step is string => typeof step === "string"),
        ),
      ).toEqual([])
    },
  )

  test.each([
    { steps: ["start", "p1:follow:github"], topic: TOPICS.github },
    { steps: ["start", "p2:unfollow:issue", "p1:follow:issue"], topic: ISSUE },
    { steps: ["start", "p1:unfollow:issue", "p2:follow:issue", "kill:p2"], topic: ISSUE },
  ])(
    "the one loss that the search knows: a heartbeat takes off what only another process follows: $steps",
    async ({ steps, topic }) => {
      const kept = await playSteps(await opening(1), steps)
      expect({
        topics: kept.map((each) => each.topic),
        known: kept.map(isTakenByAnothersHeartbeat),
      }).toEqual({
        topics: [...expandSubscriptionTopics([topic])],
        known: [true, true],
      })
    },
  )

  test("the known loss is another one as soon as one fact about one of its calls differs", async () => {
    const [lost] = await playSteps(await opening(1), ["start", "p1:follow:github"])
    const [first, ...later] = lost?.takings ?? []
    if (lost === undefined || first === undefined) throw new Error("the order lost nothing")
    const isKnownWith = (part: Partial<Taking>) =>
      isTakenByAnothersHeartbeat({ ...lost, takings: [{ ...first, ...part }, ...later] })
    expect({
      laterCalls: later.length,
      same: isKnownWith({}),
      itsOwnFollow: isKnownWith({ follower: first.process }),
      startedLater: isKnownWith({ ranAtFollow: false }),
      endedSince: isKnownWith({ runsAtEnd: false }),
      followsIt: isKnownWith({ standing: "followed" }),
      mayFollowIt: isKnownWith({ standing: "pending" }),
      followerEnded: isKnownWith({ followerNamesIt: undefined }),
      followerForgot: isKnownWith({ followerNamesIt: false }),
      withoutTheRead: isKnownWith({ calls: first.calls.filter(({ op }) => op !== "read") }),
      noCall: isTakenByAnothersHeartbeat({ ...lost, takings: [] }),
      anotherFinding: isTakenByAnothersHeartbeat({ ...lost, invariant: "restart-follows-user" }),
    }).toEqual({
      laterCalls: 1,
      same: true,
      itsOwnFollow: false,
      startedLater: false,
      endedSince: false,
      followsIt: false,
      mayFollowIt: false,
      followerEnded: true,
      followerForgot: false,
      withoutTheRead: false,
      noCall: false,
      anotherFinding: false,
    })
  })

  test("a followed topic that the last registration of its own process leaves out is not the known loss", async () => {
    const run = await opening(1)
    const topics = expandSubscriptionTopics([TOPICS.github])
    const forgetful: ExploreRun = {
      ...run,
      observe: async (drained) => {
        const seen = await run.observe(drained)
        const last = seen.log.findLast(({ process, op }) => process === "p1" && op === "subscribe")
        const log = seen.log.map((each) =>
          each === last
            ? { ...each, topics: each.topics.filter((name) => !topics.includes(name)) }
            : each,
        )
        return { ...seen, log }
      },
    }
    const kept = await playSteps(forgetful, ["start", "p1:follow:github"])
    expect(
      kept.map((each) => [each.invariant, each.topic, isTakenByAnothersHeartbeat(each)]),
    ).toEqual(topics.map((each) => ["followed-survives", each, false]))
  })

  test.each<{
    readonly what: string
    readonly steps: readonly string[]
    readonly by: string
    readonly topic: string
    readonly ops?: readonly Arrival["op"][]
    readonly isKnown: boolean
  }>([
    {
      what: "another process that never followed it",
      steps: ["start", "p1:follow:github"],
      by: "p2",
      topic: TOPICS.github,
      isKnown: true,
    },
    {
      what: "another process that follows it itself",
      steps: ["start", "p1:follow:github", "p2:follow:github", "p1:follow:github"],
      by: "p2",
      topic: TOPICS.github,
      isKnown: false,
    },
    {
      what: "another process that followed it last",
      steps: ["start", "p1:follow:github", "p2:follow:github"],
      by: "p2",
      topic: TOPICS.github,
      isKnown: false,
    },
    {
      what: "another process that started after the follow",
      steps: ["p1:follow:github", "start"],
      by: "p2",
      topic: TOPICS.github,
      isKnown: false,
    },
    {
      what: "the process that followed it",
      steps: ["p1:dispatch-removal", "p1:follow:issue"],
      by: "p1",
      topic: ISSUE,
      isKnown: false,
    },
    {
      what: "another process that has ended since",
      steps: ["start", "p1:follow:github", "kill:p2"],
      by: "p2",
      topic: TOPICS.github,
      isKnown: false,
    },
    {
      what: "another process that sends its removal again",
      steps: ["start", "p2:dispatch-removal", "p1:follow:issue"],
      by: "p2",
      topic: ISSUE,
      ops: ["unsubscribe"],
      isKnown: false,
    },
  ])(
    "a followed topic taken off by $what is the known loss: $isKnown",
    async ({ steps, by, topic, ops = ["subscribe", "read", "unsubscribe"], isKnown }) => {
      const kept = await playSteps(planted(await opening(1), by, topic, ops), steps)
      expect(
        kept.map((each) => [each.invariant, each.topic, isTakenByAnothersHeartbeat(each)]),
      ).toEqual(
        expandSubscriptionTopics([topic]).map((each) => ["followed-survives", each, isKnown]),
      )
    },
  )

  test.skipIf(process.env["HARNESS_EXPLORE_PRODUCT"] !== "1")(
    "the Claude host keeps every invariant over the explored schedules",
    async () => {
      useRowGuard(EXPLORE_GUARD_MS)
      let runs = 0
      const { found } = await explore({
        ...EXPLORE,
        isKnown: isTakenByAnothersHeartbeat,
        open: () => opening(++runs),
      })
      expect(found).toEqual({})
    },
  )
})

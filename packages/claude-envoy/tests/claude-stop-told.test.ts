import { describe, expect, spyOn, test } from "bun:test"
import {
  CLAUDE_STOP_NOT_KNOWN,
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
  STOP_NOTICES,
  STOP_WITHDREW,
} from "@legion/pi-shared/stop-told"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { until } from "@legion/test-fixtures/wait"
import { settled } from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  type ClaudeProcess,
  claudeProcess,
  type Harness,
  HOSTS,
  type Host,
  Machine,
  MESSAGE,
  personMail,
  SESSION,
  sideAnswer,
  WORDS,
} from "./stopped-session"

isolatePaneEnvironment()

const HOUR = 60 * 60_000
const MINUTE = 60_000

type Return = "the process is killed" | "the session is left and opened again"
const RETURNS: Return[] = ["the process is killed", "the session is left and opened again"]
const EACH_RETURN = HOSTS.flatMap((host) => RETURNS.map((way) => [host, way] as const))

async function restart(host: Host, machine: Machine, process: ClaudeProcess) {
  await process.kill()
  machine.dispatch = new RecordedDispatch(machine.dispatch)
  return await claudeProcess(host, machine)
}

async function comeBack(way: Return, host: Host, machine: Machine, process: ClaudeProcess) {
  if (way === "the process is killed") return await restart(host, machine, process)
  await process.leaveAndReturn()
  return process
}

const notice = (error: string, post = false) => ({
  path: post ? `/api/v1/comments/${MESSAGE}/direct-replies` : `/api/v1/messages/${MESSAGE}/reply`,
  body: expect.objectContaining({ attempt: 1, error }),
})

async function staysAway(
  machine: Machine,
  process: ClaudeProcess,
  raw: string,
  outcome: "stop-not-known" | "withdrawn",
  lines = 0,
): Promise<void> {
  expect(await process.settled(process.relay(raw))).toBe("done")
  expect(await machine.shown()).toBe(lines)
  expect(await machine.outcome()).toBe(outcome)
}

async function retryReachesOnce(
  machine: Machine,
  process: ClaudeProcess,
  post = false,
): Promise<void> {
  const retry = personMail({ attempt: 2, post })
  machine.dispatch.stores(retry)
  expect(await process.settled(process.relay(retry, 20))).toBe("done")
  expect(await machine.shown()).toBe(1)
}

async function told(process: ClaudeProcess, error: string, post = false): Promise<void> {
  await until("the person to be told", () => process.dispatch.replies.length > 0)
  expect(process.dispatch.replies).toEqual([notice(error, post)])
}

async function withdrawn(host: Host, raw: string, store: "up" | "down", post = false) {
  const machine = await new Machine().create()
  machine.dispatch.stores(raw)
  const process = await claudeProcess(host, machine)
  process.harness("has not written it")
  const reply = process.relay(raw)
  await until("Claude Code to hold the message", process.holds)
  if (store === "down") process.refuses("everything")
  const named = await process.stop()
  if (store === "up") {
    expect(named).toEqual([MESSAGE])
    expect(await process.settled(reply)).toBe("done")
    expect(await machine.outcome()).toBe("withdrawn")
  } else {
    expect(named).toEqual([])
    await told(process, STOP_NOT_SAVED, post)
    expect(await machine.outcome()).toBeUndefined()
  }
  return { machine, process }
}

interface BusyReply {
  readonly host: Host
  readonly where: string
  readonly harness: Harness
  readonly waiting: (process: ClaudeProcess, machine: Machine) => number | Promise<number>
  readonly holdsReads?: true
  readonly lines: number
}
const BUSY_REPLIES: readonly BusyReply[] = [
  {
    host: "the bridge of a pod",
    where: "the bridge still holds both",
    harness: "has not written it",
    waiting: (process) => process.link.copies(),
    lines: 0,
  },
  {
    host: "the bridge of a pod",
    where: "Claude Code has both",
    harness: "took it and lost its row",
    waiting: (process) => process.link.copies(),
    lines: 0,
  },
  {
    host: "a terminal",
    where: "the plugin still holds both",
    harness: "has not written it",
    waiting: (process, machine) => (process.holds() ? 1 + machine.dispatch.reads.length : 0),
    holdsReads: true,
    lines: 0,
  },
  {
    host: "a terminal",
    where: "both have their line and no request carried them",
    harness: "wrote it behind a busy reply",
    waiting: (_, machine) => machine.shown(),
    lines: 2,
  },
]

const TAKEN_BACK = BUSY_REPLIES.filter(({ harness }) => harness === "has not written it")

const ORDERS = [
  ["steer", "aside"],
  ["aside", "steer"],
] as const
type Order = (typeof ORDERS)[number]

async function bothWait(place: BusyReply, modes: Order) {
  const { host, harness, waiting } = place
  const machine = await new Machine().create()
  const process = await claudeProcess(host, machine)
  process.harness(harness)
  const reads = Promise.withResolvers<void>()
  if (place.holdsReads === true) machine.dispatch.readsWaitFor = reads.promise
  const mails = modes.map((mode, index) => personMail({ attempt: index + 1, mode }))
  const replies: string[] = []
  for (const mail of mails) {
    machine.dispatch.stores(mail)
    replies.push(process.relay(mail, replies.length + 1))
    await until("the message to wait behind the reply", async () => {
      return (await waiting(process, machine)) === replies.length
    })
  }
  return { machine, process, mails, replies, answerReads: reads.resolve }
}

const toldOf = (process: ClaudeProcess) =>
  process.dispatch.replies
    .map(({ body }) => [body.attempt, body.error] as const)
    .sort(([left], [right]) => (left ?? 0) - (right ?? 0))

describe("a message whose person was told of a Stop does not come back", () => {
  test.each(EACH_RETURN)(
    "on %s, a message that Claude Code had not written stays away after %s, and a Retry shows once",
    async (host, way) => {
      const raw = personMail()
      const { machine, process } = await withdrawn(host, raw, "down")
      const back = await comeBack(way, host, machine, process)
      await staysAway(machine, back, raw, "stop-not-known")
      await retryReachesOnce(machine, back)
      expect(process.dispatch.replies).toEqual([notice(STOP_NOT_SAVED)])
      if (back !== process) expect(back.dispatch.replies).toEqual([])
    },
  )

  test.each(
    HOSTS.flatMap((host) => [
      [host, "before", "stays away", 0] as const,
      [host, "after", "shows once", 1] as const,
    ]),
  )(
    "on %s, a Retry that Dispatch made %s the Stop of its first attempt %s, also where its accept gets no answer",
    async (host, order, _, shown) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(host, machine, { clockOffset: () => -HOUR })
      process.harness("has not written it")
      const first = process.relay(raw)
      await until("Claude Code to hold the message", process.holds)
      const atDispatch = Date.now() + HOUR
      const issuedAt = order === "before" ? atDispatch - MINUTE : atDispatch + MINUTE
      const retry = personMail({ attempt: 2, issuedAt })
      if (order === "before") machine.dispatch.stores(retry)
      const named = await process.stop()
      expect(named).toEqual([MESSAGE])
      expect(await process.settled(first)).toBe("done")
      machine.dispatch.takesStop(named)
      if (order === "after") machine.dispatch.stores(retry)

      machine.dispatch.refusesTakes = { status: 503, code: "UNAVAILABLE" }
      process.harness("writes its row")
      process.startTurn()
      expect(await process.settled(process.relay(retry, 2, { delivered: 1 }))).toBe("done")
      expect(await machine.shown()).toBe(shown)
    },
  )

  test("on the bridge of a pod, a Stop that takes a message back does not name it where the agent already has its Retry in the other mode", async () => {
    const raw = personMail()
    const retry = personMail({ attempt: 2, mode: "aside" })
    const machine = await new Machine().create()
    machine.dispatch.stores(raw)
    const process = await claudeProcess("the bridge of a pod", machine)
    process.harness("has not written it")
    const first = process.relay(raw)
    await until("Claude Code to hold the message", process.holds)
    machine.dispatch.stores(retry)
    process.harness("writes its row")
    expect(await process.settled(process.relay(retry, 2))).toBe("done")
    expect(await machine.shown()).toBe(1)

    expect(await process.stop()).toEqual([])
    expect(await process.settled(first)).toBe("done")
    expect(await machine.shown()).toBe(1)
    await told(process, STOP_WITHDREW)
  })

  test.each(
    BUSY_REPLIES.flatMap((place) =>
      ORDERS.map((modes) => [place.host, ...modes, place.where, place, modes] as const),
    ),
  )(
    "on %s, a Stop behind one busy reply of a message sent as %s and again as %s says what became of it, where %s",
    async (host, _first, _second, _where, place, modes) => {
      const { machine, process, mails, replies, answerReads } = await bothWait(place, modes)
      const isTakenBack = TAKEN_BACK.includes(place)
      const named = await process.stop()
      expect(named).toEqual(isTakenBack ? [MESSAGE] : [])
      machine.dispatch.takesStop(named)
      answerReads()

      process.harness("writes its row")
      process.startTurn()
      for (const reply of replies) expect(await process.settled(reply)).toBe("done")
      expect(await machine.shown()).toBe(place.lines)
      if (isTakenBack) await told(process, STOP_WITHDREW)
      else {
        await until("the person to be told of the newest attempt", () =>
          process.dispatch.replies.some(({ body }) => body.attempt === 2),
        )
        expect(toldOf(process)).toEqual([
          [1, CLAUDE_STOP_NOT_KNOWN],
          [2, CLAUDE_STOP_NOT_KNOWN],
        ])
      }

      const back = await restart(host, machine, process)
      for (const [index, mail] of mails.entries()) {
        expect(await back.settled(back.relay(mail, index + 1))).toBe("done")
      }
      expect(await machine.shown()).toBe(place.lines)
      expect([...process.prompts, ...back.prompts]).toEqual([])
    },
  )

  test.each(
    TAKEN_BACK.flatMap((place) =>
      ORDERS.map((modes) => [place.host, ...modes, place, modes] as const),
    ),
  )(
    "on %s, a first attempt sent as %s that a Stop took back with its Retry as %s is not told of again after a restart, and stays withdrawn",
    async (host, _first, _second, place, modes) => {
      const { machine, process, mails, answerReads } = await bothWait(place, modes)
      machine.dispatch.takesStop(await process.stop())
      answerReads()
      await told(process, STOP_WITHDREW)

      const back = await restart(host, machine, process)
      await until("both attempts to be read at Dispatch", () => back.dispatch.reads.length === 2)
      for (const [index, mail] of mails.entries()) {
        expect(await back.settled(back.relay(mail, index + 1))).toBe("done")
      }
      await back.kill()
      expect(back.dispatch.replies).toEqual([])
      const outcomes = (await machine.completions()).map(({ outcome }) => outcome.kind)
      expect(outcomes).toEqual(["withdrawn", "withdrawn"])
    },
  )

  test.each(TAKEN_BACK.map((place) => [place.host, place] as const))(
    "on %s, a Stop that Dispatch was away for is told of at the next start, once, and the first attempt as withdrawn",
    async (host, place) => {
      const { machine, process, mails, answerReads } = await bothWait(place, ORDERS[0])
      machine.dispatch.refusesReplies = { status: 503, code: "UNAVAILABLE" }
      expect(await process.stop()).toEqual([MESSAGE])
      answerReads()
      await until("Dispatch to refuse the notice", () => machine.dispatch.refusedReplies.length > 0)

      const back = await restart(host, machine, process)
      await until("both attempts to be told of", () => back.dispatch.replies.length === 2)
      expect(toldOf(back)).toEqual([
        [1, STOP_WITHDREW],
        [2, STOP_NOT_SAVED],
      ])

      const third = await restart(host, machine, back)
      await until("the first attempt to be read at Dispatch", () => third.dispatch.reads.length > 0)
      for (const [index, mail] of mails.entries()) {
        expect(await third.settled(third.relay(mail, index + 1))).toBe("done")
      }
      expect(third.dispatch.replies).toEqual([])
      expect(await machine.shown()).toBe(0)
    },
  )

  test("on the bridge of a pod, a Stop that takes one attempt back while Claude Code has its Retry says so of each", async () => {
    const machine = await new Machine().create()
    const process = await claudeProcess("the bridge of a pod", machine)
    for (const [attempt, harness] of [
      [1, "has not written it"],
      [2, "took it and lost its row"],
    ] as const) {
      const mail = personMail({ attempt, mode: attempt === 1 ? "steer" : "aside" })
      process.harness(harness)
      machine.dispatch.stores(mail)
      process.relay(mail, attempt)
      await until("the bridge to get it", () => process.link.copies() === attempt)
    }
    expect(await process.stop()).toEqual([])
    await until("both attempts to be told of", () => process.dispatch.replies.length === 2)
    expect(toldOf(process)).toEqual([
      [1, STOP_WITHDREW],
      [2, CLAUDE_STOP_NOT_KNOWN],
    ])
  })

  test.each([
    ["the bridge of a pod", "took it and lost its row"],
    ["a terminal", "wrote it as a step began"],
  ] as const)(
    "on %s, a Stop that takes a Retry back while Claude Code has the attempt before it says so of each",
    async (host, harness) => {
      const machine = await new Machine().create()
      const process = await claudeProcess(host, machine)
      const isBridge = host === "the bridge of a pod"
      const reads = Promise.withResolvers<void>()
      const [first, retry] = [personMail(), personMail({ attempt: 2, mode: "aside" })]
      process.harness(harness)
      machine.dispatch.stores(first)
      process.relay(first)
      await until("Claude Code to have the first attempt", () =>
        isBridge ? process.link.copies() === 1 : process.holds(),
      )
      machine.dispatch.readsWaitFor = reads.promise
      process.harness("has not written it")
      machine.dispatch.stores(retry)
      process.relay(retry, 2)
      await until("the Retry to wait", () =>
        isBridge ? process.link.copies() === 2 : machine.dispatch.reads.length > 0,
      )
      expect(await process.stop()).toEqual([])
      reads.resolve()
      await until("both attempts to be told of", () => process.dispatch.replies.length === 2)
      expect(toldOf(process)).toEqual([
        [1, CLAUDE_STOP_NOT_KNOWN],
        [2, STOP_WITHDREW],
      ])
    },
  )

  test("on the bridge of a pod, a Stop that takes a message back tells of that attempt, and the answer to it as a side question stays", async () => {
    const machine = await new Machine().create()
    const process = await claudeProcess("the bridge of a pod", machine)
    process.harness("has not written it")
    const [raw, aside] = [personMail(), personMail({ attempt: 2, mode: "btw" })]
    machine.dispatch.stores(raw)
    const first = process.relay(raw)
    await until("Claude Code to hold the message", process.holds)
    machine.dispatch.stores(aside)
    expect(await process.settled(process.relay(aside, 2, { delivered: 1 }))).toBe("done")

    expect(await process.stop()).toEqual([])
    expect(await process.settled(first)).toBe("done")
    await until("the first attempt to be told of", () => process.dispatch.replies.length === 2)
    expect(process.dispatch.replies.map(({ body }) => body)).toEqual([
      expect.objectContaining({ attempt: 2, body: sideAnswer(WORDS) }),
      expect.objectContaining({ attempt: 1, error: STOP_WITHDREW }),
    ])
    expect(await machine.shown()).toBe(0)
  })

  async function withStandingLine(mode: Order[number] = "steer") {
    const raw = personMail({ mode })
    const machine = await new Machine().create()
    machine.dispatch.stores(raw)
    const process = await claudeProcess("a terminal", machine)
    process.harness("wrote it behind a busy reply")
    const reply = process.relay(raw)
    await until("the message to have its line", async () => (await machine.shown()) === 1)
    return { machine, process, raw, reply }
  }

  test("on a terminal, a Stop while a message has its line, and no request carried it, says that its outcome is not known, and the message stays away after a restart", async () => {
    const { machine, process, raw, reply } = await withStandingLine()
    expect(await process.stop()).toEqual([])
    expect(await process.settled(reply)).toBe("done")
    expect(process.dispatch.replies).toEqual([notice(CLAUDE_STOP_NOT_KNOWN)])
    expect(await machine.stopNotes()).toBe(1)

    const back = await restart("a terminal", machine, process)
    await staysAway(machine, back, raw, "stop-not-known", 1)
    expect(await machine.stopNotes()).toBe(1)
    expect(back.dispatch.replies).toEqual([])
  })

  test.each(["in the same process", "after a restart"] as const)(
    "on a terminal, a Retry in the other mode of a message whose line stood at a Stop shows once, %s",
    async (when) => {
      const { machine, process, reply } = await withStandingLine()
      await process.stop()
      expect(await process.settled(reply)).toBe("done")
      const back =
        when === "after a restart" ? await restart("a terminal", machine, process) : process
      back.harness("writes its row")
      back.startTurn()

      const retry = personMail({ attempt: 2, mode: "aside" })
      machine.dispatch.stores(retry)
      for (let time = 0; time < 2; time += 1) {
        expect(await back.settled(back.relay(retry, 20))).toBe("done")
        expect(await machine.shown()).toBe(2)
      }
    },
  )

  test.each(ORDERS.map((modes) => [...modes, modes] as const))(
    "on a terminal, a Stop while a message sent as %s has its line and its Retry as %s has none says that the outcome of the first is not known, and takes the Retry back",
    async (_first, _second, [mode, retryMode]) => {
      const { machine, process, reply } = await withStandingLine(mode)
      const reads = Promise.withResolvers<void>()
      machine.dispatch.readsWaitFor = reads.promise
      const retry = personMail({ attempt: 2, mode: retryMode })
      machine.dispatch.stores(retry)
      const replies = [reply, process.relay(retry, 2)]
      await until("Dispatch to be asked about the Retry", () => machine.dispatch.reads.length === 1)

      const named = await process.stop()
      expect(named).toEqual([MESSAGE])
      machine.dispatch.takesStop(named)
      reads.resolve()
      process.harness("writes its row")
      process.startTurn()
      for (const each of replies) expect(await process.settled(each)).toBe("done")
      expect(toldOf(process)).toEqual([[1, CLAUDE_STOP_NOT_KNOWN]])
      expect(await machine.outcome(2)).toBe("withdrawn")
      expect(await machine.shown()).toBe(1)
    },
  )

  test("on a terminal, a Stop whose note Claude Code refuses says that the outcome of the message with its line is not known", async () => {
    const { machine, process, raw, reply } = await withStandingLine()
    process.refuseStopNote()
    await expect(process.stop()).rejects.toThrow("Claude Code refused the note")
    await told(process, CLAUDE_STOP_NOT_KNOWN)

    process.harness("writes its row")
    process.startTurn()
    expect(await process.settled(reply)).toBe("done")
    const back = await restart("a terminal", machine, process)
    expect(await back.settled(back.relay(raw))).toBe("done")
    expect([await machine.shown(), await machine.stopNotes()]).toEqual([1, 0])
    expect(process.dispatch.replies).toHaveLength(1)
    expect(back.dispatch.replies).toEqual([])
  })

  test.each([
    ["a person's direct message", "that its outcome is not known", true],
    ["a comment on an issue", "nothing", false],
  ] as const)(
    "on a terminal, a Stop while the card of %s stands tells the person %s, and the card shows",
    async (_card, _told, isDirect) => {
      const issue = { direct_session_id: null, issue_key: "CORE-1", artifact_id: null }
      const raw = isDirect
        ? personMail()
        : personPostFrame({
            session: SESSION,
            eventId: "event-1",
            postId: MESSAGE,
            body: WORDS,
            owner: issue,
          })
      const machine = await new Machine().create()
      machine.dispatch.storesAccepted(raw)
      const process = await claudeProcess("a terminal", machine)
      process.harness("wrote it behind a busy reply")
      const reply = process.relay(raw)
      await until("the card to have its line", async () => (await machine.shown()) === 1)
      expect(await process.stop()).toEqual([])

      process.harness("writes its row")
      process.startTurn()
      expect(await process.settled(reply)).toBe("done")
      expect(await machine.shown()).toBe(1)
      expect(process.dispatch.replies).toEqual(isDirect ? [notice(CLAUDE_STOP_NOT_KNOWN)] : [])
    },
  )

  test.each(EACH_RETURN)(
    "on %s, a direct post that was told as not known stays away after %s with no second accept, and a Retry shows once",
    async (host, way) => {
      const raw = personMail({ post: true })
      const { machine, process } = await withdrawn(host, raw, "down", true)
      const accepted = [`${MESSAGE}#1`]
      expect(process.dispatch.accepts).toEqual(accepted)
      const back = await comeBack(way, host, machine, process)
      await staysAway(machine, back, raw, "stop-not-known")
      expect(back.dispatch.accepts).toEqual(back === process ? accepted : [])
      await retryReachesOnce(machine, back, true)
      expect(process.dispatch.replies).toEqual([notice(STOP_NOT_SAVED, true)])
    },
  )

  test.each(
    HOSTS.flatMap((host) =>
      (["message", "direct post"] as const).map((kind) => [host, kind] as const),
    ),
  )(
    "on %s, a %s whose accept Dispatch refuses as withdrawn ends in the records, and the next start asks nothing",
    async (host, kind) => {
      const post = kind === "direct post"
      const raw = personMail({ post })
      const machine = await new Machine().create()
      machine.dispatch.refusesWithdrawn = true
      machine.dispatch.stores(raw)
      machine.dispatch.takesStop([MESSAGE])
      const process = await claudeProcess(host, machine)
      await staysAway(machine, process, raw, "withdrawn")
      expect(process.dispatch.accepts).toEqual([`${MESSAGE}#1`])

      const back = await restart(host, machine, process)
      await staysAway(machine, back, raw, "withdrawn")
      expect(back.dispatch.accepts).toEqual([])
      expect(back.dispatch.reads).toEqual([])
      expect([...process.dispatch.replies, ...back.dispatch.replies]).toEqual([])
      await retryReachesOnce(machine, back, post)
    },
  )

  test.each(EACH_RETURN)(
    "on %s, a message that Claude Code already had stays away after %s, and a Retry shows once",
    async (host, way) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(host, machine)
      process.harness("took it and lost its row")
      process.relay(raw)
      await until("Claude Code to hold the message", process.holds)
      process.refuses("saves")
      expect(await process.stop()).toEqual([])
      await told(process, CLAUDE_STOP_NOT_KNOWN)

      const back = await comeBack(way, host, machine, process)
      expect(await machine.outcome()).toBeUndefined()
      await staysAway(machine, back, raw, "stop-not-known")
      await retryReachesOnce(machine, back)
      expect(process.dispatch.replies).toHaveLength(1)
      if (back !== process) expect(back.dispatch.replies).toEqual([])
    },
  )

  test.each(EACH_RETURN)(
    "on %s, a message told before Dispatch was asked to accept it stays away after %s, and a Retry shows once",
    async (host, way) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(host, machine)
      process.refuses("everything")
      process.relay(raw)
      await settled()
      expect(await process.stop()).toEqual([])
      await told(process, STOP_NOT_SAVED)
      expect(process.dispatch.accepts).toEqual([])

      const back = await comeBack(way, host, machine, process)
      await staysAway(machine, back, raw, "stop-not-known")
      await retryReachesOnce(machine, back)
    },
  )

  test.each(
    HOSTS.flatMap((host) => STOP_NOTICES.map((text, index) => [host, index, text] as const)),
  )(
    "on %s, an attempt that failed with notice %i of a Stop stays away: %s",
    async (host, _, text) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.storesFailed(raw, text)
      const process = await claudeProcess(host, machine)
      await staysAway(machine, process, raw, "stop-not-known")
      expect(process.dispatch.replies).toEqual([])
    },
  )

  test.each(
    HOSTS.flatMap((host) =>
      (
        [
          ["waits", "ACCEPT_SUPERSEDED"],
          ["was accepted", "ACCEPT_ALREADY_ACCEPTED"],
        ] as const
      ).map(([retry, code]) => [host, retry, code] as const),
    ),
  )(
    "on %s, a message that was told stays away while its Retry %s, for which Dispatch refuses it with %s",
    async (host, _, code) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.storesFailed(raw, STOP_NOT_SAVED)
      const later = personMail({ attempt: 2 })
      if (code === "ACCEPT_SUPERSEDED") machine.dispatch.stores(later)
      else machine.dispatch.storesAccepted(later)
      const process = await claudeProcess(host, machine)
      await staysAway(machine, process, raw, "stop-not-known")
      await retryReachesOnce(machine, process)
    },
  )

  test.each(
    HOSTS.flatMap((host) =>
      (
        [
          ["failed for another reason", "the listener did not take the message", false],
          ["failed for another reason before its Retry", "superseded by a retry", true],
          ["was superseded and never told", undefined, true],
        ] as const
      ).map(([state, error, retried]) => [host, state, error, retried] as const),
    ),
  )("on %s, an attempt that %s still shows its card", async (host, _, error, retried) => {
    const raw = personMail()
    const machine = await new Machine().create()
    if (error === undefined) machine.dispatch.stores(raw)
    else machine.dispatch.storesFailed(raw, error)
    if (retried) machine.dispatch.stores(personMail({ attempt: 2 }))
    const process = await claudeProcess(host, machine)
    expect(await process.settled(process.relay(raw))).toBe("done")
    expect(await machine.shown()).toBe(1)
    expect(await machine.outcome()).toBe("conversation")
  })

  test.each(HOSTS)(
    "on %s, a first delivery that Dispatch accepts asks Dispatch for nothing more",
    async (host) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(host, machine)
      expect(await process.settled(process.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(1)
      expect(process.dispatch.accepts).toEqual([`${MESSAGE}#1`])
      expect(process.dispatch.reads).toEqual([])
    },
  )

  test.each(
    HOSTS.flatMap((host) =>
      (["whose attempt is on record", "whose accept is refused"] as const).map(
        (when) => [host, when] as const,
      ),
    ),
  )(
    "on %s, a message %s goes back each time while Dispatch does not say what its person was told",
    async (host, when) => {
      const raw = personMail()
      const machine = await new Machine().create()
      if (when === "whose attempt is on record") await machine.begun(raw)
      machine.dispatch.storesFailed(raw, STOP_NOT_SAVED)
      machine.dispatch.silent = true
      const process = await claudeProcess(host, machine)
      for (let time = 0; time < 4; time += 1) {
        expect(await process.settled(process.relay(raw))).toBe("nak")
      }
      expect(await machine.shown("ship the release")).toBe(0)
      expect(await machine.outcome()).toBeUndefined()

      machine.dispatch.silent = false
      await staysAway(machine, process, raw, "stop-not-known")
    },
  )

  test.each(HOSTS)(
    "on %s, messages that go back while Dispatch refuses the sign-in of the session leave one line in the log",
    async (host) => {
      const lines: string[] = []
      const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
        if (String(chunk).includes("went back to the listener")) lines.push(String(chunk))
        return true
      })
      try {
        const machine = await new Machine().create()
        const mails = [personMail(), personMail({ attempt: 2 })]
        for (const raw of mails) machine.dispatch.storesFailed(raw, STOP_NOT_SAVED)
        machine.dispatch.refusesReads = { status: 401, code: "UNAUTHENTICATED" }
        const claude = await claudeProcess(host, machine)
        const goesBack = async (raw: string): Promise<void> => {
          const reply = claude.relay(raw, mails.indexOf(raw) + 1)
          expect(await claude.settled(reply)).toBe("nak")
        }
        for (const raw of [...mails, ...mails]) await goesBack(raw)
        expect(lines).toHaveLength(1)

        machine.dispatch.silent = true
        for (const raw of mails) await goesBack(raw)
        expect(lines).toHaveLength(2)
      } finally {
        stderr.mockRestore()
      }
    },
  )

  test.each(
    HOSTS.flatMap((host) =>
      (
        [
          ["whose attempt is on record", { status: 403, code: "FORBIDDEN" }],
          ["whose accept is refused", { status: 404, code: "MESSAGE_NOT_FOUND" }],
        ] as const
      ).map(([when, refusal]) => [host, when, refusal] as const),
    ),
  )(
    "on %s, a message %s neither shows nor runs where Dispatch refuses to say what its person was told, and the agent hears so after the last try",
    async (host, when, refusal) => {
      const raw = personMail()
      const machine = await new Machine().create()
      if (when === "whose attempt is on record") await machine.begun(raw)
      machine.dispatch.storesFailed(raw, STOP_NOT_SAVED)
      machine.dispatch.refusesReads = refusal
      const process = await claudeProcess(host, machine)
      for (const answer of ["nak", "nak", "done"]) {
        expect(await machine.outcome()).toBeUndefined()
        expect(await process.settled(process.relay(raw))).toBe(answer)
      }
      expect(await machine.shown("message not shown")).toBe(1)
      expect(await machine.shown("")).toBe(1)
      expect(process.prompts).toEqual([])
      expect(await machine.outcome()).toBe("failed")
    },
  )

  test.each(HOSTS)(
    "on %s, a Stop reaches a message while Dispatch is asked what its person was told",
    async (host) => {
      const raw = personMail()
      const machine = await new Machine().create()
      await machine.begun(raw)
      machine.dispatch.storesAccepted(raw)
      const asking = Promise.withResolvers<void>()
      machine.dispatch.readsWaitFor = asking.promise
      const process = await claudeProcess(host, machine)
      const reply = process.relay(raw)
      await until("Dispatch to be asked", () => process.dispatch.reads.length > 0)
      expect(await process.stop()).toEqual([MESSAGE])
      machine.dispatch.silent = true
      asking.resolve()
      expect(await process.settled(reply)).toBe("done")
      expect(await machine.outcome()).toBe("withdrawn")
      expect(await machine.shown()).toBe(0)
    },
  )

  test.each(HOSTS)(
    "on %s, a message that Dispatch shows as withdrawn stays away where the records lost that",
    async (host) => {
      const raw = personMail()
      const { machine, process } = await withdrawn(host, raw, "up")
      machine.dispatch.takesStop([MESSAGE])
      await process.kill()
      await machine.forgetOutcomes()
      const back = await restart(host, machine, process)
      expect(await machine.outcome()).toBeUndefined()
      await staysAway(machine, back, raw, "withdrawn")
      expect(back.dispatch.replies).toEqual([])
      await retryReachesOnce(machine, back)
    },
  )

  test.each(HOSTS)(
    "on %s, a message whose row is in the conversation is handled, whatever Dispatch says",
    async (host) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(host, machine)
      process.harness("took it and lost its row")
      process.relay(raw)
      await until("Claude Code to hold the message", process.holds)
      process.refuses("saves")
      await process.stop()
      await told(process, CLAUDE_STOP_NOT_KNOWN)
      await process.writeLostRow()

      const back = await restart(host, machine, process)
      expect(await back.settled(back.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(1)
      expect(await machine.outcome()).toBe("conversation")
      expect(back.dispatch.reads).toEqual([])
    },
  )

  test.each([
    ["queued", ["queued"] as const],
    ["started", ["queued", "started"] as const],
  ] as const)(
    "a command on record as %s neither runs nor gets a second answer after its person was told of a Stop",
    async (_, states) => {
      const raw = personMail({ body: "/review the plan" })
      const machine = await new Machine().create()
      await machine.begun(raw, ...states)
      machine.dispatch.storesAccepted(raw)
      machine.dispatch.storesFailed(raw, STOP_NOT_SAVED_COMMAND)
      const process = await claudeProcess("a terminal", machine)
      await staysAway(machine, process, raw, "stop-not-known")
      expect(process.ran).toEqual([])
      expect(process.dispatch.replies).toEqual([])
    },
  )
})

function cutMail(): string {
  const frame = JSON.parse(personMail()) as { readonly payload: string }
  const payload = JSON.parse(frame.payload) as { readonly event: { readonly payload: object } }
  const { event } = payload
  return JSON.stringify({
    ...frame,
    payload: JSON.stringify({
      ...payload,
      event: { ...event, payload: { ...event.payload, body_truncated: true } },
    }),
  })
}

interface Place {
  readonly where: string
  readonly hosts: readonly Host[]
  readonly reach: (process: ClaudeProcess, raw: string) => Promise<string | undefined>
  readonly afterStop?: (process: ClaudeProcess) => void
  readonly named: boolean
  readonly answer?: "done" | "nak"
  readonly outcome: "withdrawn" | "conversation" | "stop-not-known"
}
const POD: readonly Host[] = ["the bridge of a pod"]
const PLACES: readonly Place[] = [
  {
    where: "waits in Envoy",
    hosts: HOSTS,
    reach: async () => undefined,
    named: false,
    outcome: "conversation",
  },
  {
    where: "waits in the plugin for what a new link to the bridge can do",
    hosts: POD,
    async reach(process, raw) {
      await process.link.lose("withheld")
      const reply = process.relay(raw)
      await until("the plugin to hold the message", process.holds)
      return reply
    },
    afterStop: (process) => process.link.giveAbilities(),
    named: true,
    answer: "done",
    outcome: "withdrawn",
  },
  {
    where: "waits at the bridge as a card, since Dispatch did not give the accept to this session",
    hosts: POD,
    async reach(process, raw) {
      process.dispatch.storesAccepted(raw)
      process.harness("has not written it")
      const reply = process.relay(raw)
      await until("the bridge to hold the message", process.holds)
      return reply
    },
    named: true,
    answer: "done",
    outcome: "withdrawn",
  },
  {
    where: "went back to Envoy when its link to the bridge broke, while the bridge still has it",
    hosts: POD,
    async reach(process, raw) {
      process.harness("has not written it")
      const reply = process.relay(raw)
      await until("the bridge to hold the message", process.holds)
      await process.link.lose("given")
      return reply
    },
    named: false,
    answer: "nak",
    outcome: "conversation",
  },
  {
    where: "is in the conversation, while its record is not saved yet",
    hosts: ["a terminal"],
    async reach(process, raw) {
      process.harness("wrote it and has not named its row")
      const reply = process.relay(raw)
      await until("Claude Code to write the message", process.holds)
      return reply
    },
    named: false,
    answer: "done",
    outcome: "stop-not-known",
  },
  {
    where: "is in the conversation",
    hosts: HOSTS,
    async reach(process, raw) {
      const reply = process.relay(raw)
      expect(await process.settled(reply)).toBe("done")
      return reply
    },
    named: false,
    answer: "done",
    outcome: "conversation",
  },
]

type Form = "as the person's turn" | "as a card"
const FORMS: readonly Form[] = ["as the person's turn", "as a card"]

function storesFor(form: Form, machine: Machine, raw: string): void {
  if (form === "as a card") machine.dispatch.storesAccepted(raw)
  else machine.dispatch.stores(raw)
}

async function waitingOnce(form: Form, isGiven = false) {
  const raw = personMail()
  const machine = await new Machine().create()
  storesFor(form, machine, raw)
  const process = await claudeProcess("the bridge of a pod", machine)
  process.harness(isGiven ? "took it and lost its row" : "has not written it")
  const again = process.relay(raw)
  await until("the bridge to hold the message", process.holds)
  return { machine, process, raw, again }
}

async function waitingTwice(form: Form, isGiven: boolean) {
  const once = await waitingOnce(form, isGiven)
  const { process, raw } = once
  await process.link.lose("given")
  expect(await process.settled(once.again)).toBe("nak")
  process.harness("has not written it")
  const again = process.relay(raw)
  await until("the bridge to get the second copy", () => process.link.copies() === 2)
  return { ...once, again }
}

async function comingAgain(form: Form, step: "prepares it" | "reads its whole body") {
  const raw = cutMail()
  const machine = await new Machine().create()
  storesFor(form, machine, raw)
  const process = await claudeProcess("the bridge of a pod", machine)
  process.harness("took it and lost its row")
  const first = process.relay(raw)
  await until("the bridge to hold the message", process.holds)
  await process.link.lose("given")
  expect(await process.settled(first)).toBe("nak")

  const { dispatch } = machine
  const told = Promise.withResolvers<void>()
  const body = Promise.withResolvers<void>()
  dispatch.reads.length = 0
  dispatch.readsWaitFor = told.promise
  const again = process.relay(raw)
  await until("Dispatch to be asked what the person was told", () => dispatch.reads.length === 1)
  dispatch.readsWaitFor = body.promise
  if (step === "reads its whole body") {
    told.resolve()
    await until("Dispatch to be asked for the body", () => dispatch.reads.length === 2)
  }
  const goOn = (): void => {
    told.resolve()
    body.resolve()
  }
  return { machine, process, raw, again, goOn }
}

describe("a Stop names a message by where it is, and only once that is saved", () => {
  test.each(
    PLACES.flatMap((place) => place.hosts.map((host) => [host, place.where, place] as const)),
  )("on %s, a message that %s", async (host, _, { reach, afterStop, named, answer, outcome }) => {
    const raw = personMail()
    const machine = await new Machine().create()
    machine.dispatch.stores(raw)
    const process = await claudeProcess(host, machine)
    const reply = await reach(process, raw)
    const withdrawn = await process.stop()
    expect(withdrawn).toEqual(named ? [MESSAGE] : [])
    machine.dispatch.takesStop(withdrawn)
    process.harness("writes its row")
    process.startTurn()
    afterStop?.(process)
    if (reply !== undefined && answer !== undefined) {
      expect(await process.settled(reply)).toBe(answer)
    }
    expect(await process.settled(process.relay(raw))).toBe("done")
    const shown = outcome === "withdrawn" ? 0 : 1
    expect(await machine.shown()).toBe(shown)
    expect(await machine.outcome()).toBe(outcome)

    const back = await restart(host, machine, process)
    expect(await back.settled(back.relay(raw))).toBe("done")
    expect(await machine.shown()).toBe(shown)
    const notices = outcome === "stop-not-known" ? [notice(CLAUDE_STOP_NOT_KNOWN)] : []
    expect([...process.dispatch.replies, ...back.dispatch.replies]).toEqual(notices)
  })

  test.each([
    ["as the person's turn", "once"],
    ["as a card", "once"],
    ["as the person's turn", "twice"],
  ] as const)(
    "a message that the bridge got %s, and holds %s, is refused to its person when the bridge withdraws it with no Stop of this session",
    async (form, copies) => {
      const { machine, process, again } =
        copies === "twice" ? await waitingTwice(form, false) : await waitingOnce(form)
      process.link.withdraw()
      expect(await process.settled(again)).toBe("done")
      expect(process.dispatch.replies).toEqual([notice(expect.stringContaining("did not run"))])
      expect(await machine.outcome()).toBe("refused")
    },
  )

  test.each([...FORMS])(
    "a message that went to the bridge %s, and comes again after a Stop took its first copy there, is refused to its person when the bridge withdraws it with no Stop of this session",
    async (form) => {
      const { machine, process, raw, again } = await waitingOnce(form)
      await process.link.lose("given")
      expect(await process.settled(again)).toBe("nak")
      expect(await process.stop()).toEqual([])

      process.startTurn()
      const second = process.relay(raw)
      await until("the bridge to hold the second copy", process.holds)
      process.link.withdraw()
      expect(await process.settled(second)).toBe("done")
      expect(process.dispatch.replies).toEqual([notice(expect.stringContaining("did not run"))])
      expect(await machine.outcome()).toBe("refused")
    },
  )

  test("a Stop names no message while the session has no records open", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    machine.dispatch.stores(raw)
    const process = await claudeProcess("the bridge of a pod", machine)
    process.harness("has not written it")
    process.relay(raw)
    await until("the bridge to hold the message", process.holds)
    await process.leaveWithoutRecords()
    expect(await process.stop()).toEqual([])
    expect(await machine.shown()).toBe(0)
  })

  test.each([
    ["as the person's turn", "prepares it", "has no line of the first copy", "stop-not-known"],
    [
      "as the person's turn",
      "reads its whole body",
      "has no line of the first copy",
      "stop-not-known",
    ],
    ["as the person's turn", "prepares it", "holds the first copy", "conversation"],
    ["as the person's turn", "reads its whole body", "holds the first copy", "conversation"],
    ["as a card", "prepares it", "has no line of the first copy", "stop-not-known"],
    ["as a card", "reads its whole body", "has no line of the first copy", "stop-not-known"],
  ] as const)(
    "a message that a broken link gave to the bridge %s, and that comes again, is not called withdrawn by a Stop while the plugin %s and the conversation %s",
    async (form, step, _, outcome) => {
      const { machine, process, raw, again, goOn } = await comingAgain(form, step)
      if (outcome === "conversation") await process.link.echo()
      const stopping = process.stop()
      goOn()
      expect(await stopping).toEqual([])
      expect(await process.settled(again)).toBe("done")
      expect(await machine.outcome()).toBe(outcome)
      const notices = outcome === "conversation" ? [] : [notice(CLAUDE_STOP_NOT_KNOWN)]
      expect(process.dispatch.replies).toEqual(notices)

      const back = await restart("the bridge of a pod", machine, process)
      expect(await back.settled(back.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(outcome === "conversation" ? 1 : 0)
    },
  )

  test.each(
    FORMS.flatMap((form) => [
      [form, "still waits there", "withdrawn"] as const,
      [form, "is with Claude Code", "stop-not-known"] as const,
      [form, "is in the conversation", "conversation"] as const,
    ]),
  )(
    "a message that went to the bridge %s, comes again after a broken link and waits there as a card, starts no turn after a Stop while its first copy %s",
    async (form, _, outcome) => {
      const { machine, process, raw, again } = await waitingTwice(form, outcome !== "withdrawn")
      if (outcome === "conversation") await process.link.echo()
      const named = await process.stop()
      machine.dispatch.takesStop(named)
      expect(await process.settled(again)).toBe("done")
      const shown = outcome === "conversation" ? 1 : 0
      expect(await machine.shown()).toBe(shown)
      expect(named).toEqual(outcome === "withdrawn" ? [MESSAGE] : [])
      expect(await machine.outcome()).toBe(outcome)
      const notices = outcome === "stop-not-known" ? [notice(CLAUDE_STOP_NOT_KNOWN)] : []
      expect(process.dispatch.replies).toEqual(notices)

      const back = await restart("the bridge of a pod", machine, process)
      expect(await back.settled(back.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(shown)
    },
  )

  test.each(
    FORMS.flatMap((form) => [
      [form, "Claude Code may have the first copy"] as const,
      [form, "Claude Code may have the second copy, and never got the first"] as const,
    ]),
  )(
    "a message that went to the bridge %s, and comes again after a first Stop, is not called withdrawn by a second Stop while %s, and a Retry is a message of its own",
    async (form, given) => {
      const isSecond = given !== "Claude Code may have the first copy"
      const { machine, process, raw, again } = await waitingOnce(form, !isSecond)
      await process.link.lose("given")
      expect(await process.settled(again)).toBe("nak")
      if (isSecond) {
        process.link.withdraw()
        process.harness("took it and lost its row")
        const second = process.relay(raw)
        await until("the bridge to hold the second copy", process.holds)
        await process.link.lose("given")
        expect(await process.settled(second)).toBe("nak")
      }
      expect(await process.stop()).toEqual([])

      process.startTurn()
      process.harness("has not written it")
      const last = process.relay(raw)
      await until("the bridge to hold the last copy", process.holds)
      expect(await process.stop()).toEqual([])
      expect(await process.settled(last)).toBe("done")
      expect(await machine.outcome()).toBe("stop-not-known")
      expect(process.dispatch.replies).toEqual([notice(CLAUDE_STOP_NOT_KNOWN)])

      process.startTurn()
      const stopped = personMail({ attempt: 2 })
      storesFor(form, machine, stopped)
      const retry = process.relay(stopped, 20)
      await until("the bridge to hold the Retry", process.holds)
      const named = await process.stop()
      expect(named).toEqual([MESSAGE])
      machine.dispatch.takesStop(named)
      expect(await process.settled(retry)).toBe("done")
      expect(await machine.shown()).toBe(0)

      process.startTurn()
      process.harness("writes its row")
      const running = personMail({ attempt: 3 })
      storesFor(form, machine, running)
      expect(await process.settled(process.relay(running, 21))).toBe("done")
      expect(await machine.shown()).toBe(1)
      expect(process.dispatch.replies).toHaveLength(1)
    },
  )
})

describe("a Stop of a message that an earlier process took, and whose row is missing", () => {
  async function givenAndKilled(host: Host, machine: Machine, raw: string) {
    machine.dispatch.stores(raw)
    const process = await claudeProcess(host, machine)
    process.harness("took it and lost its row")
    process.relay(raw)
    await until("Claude Code to hold the message", process.holds)
    return await restart(host, machine, process)
  }

  async function onlyTaken(host: Host, machine: Machine, raw: string) {
    await machine.begun(raw)
    machine.dispatch.storesAccepted(raw)
    return await claudeProcess(host, machine)
  }

  test.each(
    HOSTS.flatMap((host) =>
      (["asks Dispatch about it", "has handed it to Claude Code"] as const).flatMap((moment) => [
        [host, "gave it to Claude Code", moment, "stop-not-known"] as const,
        [host, "did not give it to Claude Code", moment, "withdrawn"] as const,
      ]),
    ),
  )(
    "on %s, where that process %s and this one %s, ends as %s, and a Retry shows once",
    async (host, before, moment, outcome) => {
      const raw = personMail()
      const machine = await new Machine().create()
      const earlier = before === "gave it to Claude Code" ? givenAndKilled : onlyTaken
      const back = await earlier(host, machine, raw)
      const isAsking = moment === "asks Dispatch about it"
      const asking = Promise.withResolvers<void>()
      if (isAsking) machine.dispatch.readsWaitFor = asking.promise
      back.harness("has not written it")
      const reply = back.relay(raw)
      await until(`the moment when the process ${moment}`, () =>
        isAsking ? back.dispatch.reads.length > 0 : back.holds(),
      )
      const named = await back.stop()
      asking.resolve()
      expect(await back.settled(reply)).toBe("done")
      expect(named).toEqual(outcome === "withdrawn" ? [MESSAGE] : [])
      machine.dispatch.takesStop(named)
      const notices = outcome === "withdrawn" ? [] : [notice(CLAUDE_STOP_NOT_KNOWN)]
      expect(back.dispatch.replies).toEqual(notices)

      back.startTurn()
      back.harness("writes its row")
      await staysAway(machine, back, raw, outcome)
      await retryReachesOnce(machine, back)
      expect(back.dispatch.replies).toEqual(notices)
    },
  )
})

describe("a later copy of a message that still waits at the bridge is the same message", () => {
  const WAYS = FORMS.flatMap((form) =>
    (
      [
        "its link broke",
        "the plugin restarted",
        "the plugin restarted and then its link broke",
      ] as const
    ).map((way) => [form, way] as const),
  )
  type Way = (typeof WAYS)[number][1]

  async function laterCopy(form: Form, way: Way) {
    const { machine, process, raw, again: first } = await waitingOnce(form)
    let back = process
    let later = first
    const breakLink = async () => {
      await back.link.lose("given")
      expect(await back.settled(later)).toBe("nak")
    }
    const comeAgain = async () => {
      const copies = back.link.copies()
      later = back.relay(raw)
      await until("the bridge to get the later copy", () => back.link.copies() === copies + 1)
    }
    if (way === "its link broke") await breakLink()
    else {
      await process.kill("the plugin")
      machine.dispatch = new RecordedDispatch(machine.dispatch)
      back = await claudeProcess("the bridge of a pod", machine, { plugin: process.nextPlugin })
      back.harness("has not written it")
    }
    await comeAgain()
    if (way === "the plugin restarted and then its link broke") {
      await breakLink()
      await comeAgain()
    }
    return { machine, process, back, raw, first, later, copies: back.link.copies() }
  }
  const outcomes = async (machine: Machine) =>
    (await machine.completions()).map(({ outcome }) => outcome.kind)

  test.each(WAYS)(
    "a message that went to the bridge %s, and comes again after %s, reaches Claude Code once",
    async (form, way) => {
      const { machine, process, back, raw, first, later, copies } = await laterCopy(form, way)
      await back.link.send()
      expect(await back.settled(later)).toBe("done")
      expect(await back.settled(back.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(1)
      expect(await outcomes(machine)).toEqual(["conversation"])
      expect([...process.dispatch.replies, ...back.dispatch.replies]).toEqual([])
      expect(back.link.copies()).toBe(copies)
      if (way === "its link broke") expect(process.ends(first)).toEqual(["nak"])
    },
  )

  test.each(WAYS)(
    "a message that went to the bridge %s, and comes again after %s, is withdrawn once by a Stop",
    async (form, way) => {
      const { machine, process, back, raw, later } = await laterCopy(form, way)
      const named = await back.stop()
      expect(named).toEqual([MESSAGE])
      machine.dispatch.takesStop(named)
      expect(await back.settled(later)).toBe("done")
      back.startTurn()
      back.harness("writes its row")
      await back.link.send()
      expect(await back.settled(back.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(0)
      expect(await outcomes(machine)).toEqual(["withdrawn"])
      expect([...process.dispatch.replies, ...back.dispatch.replies]).toEqual([])
    },
  )

  test.each(WAYS)(
    "a message that went to the bridge %s, and comes again after %s, comes once more if Claude Code drops it",
    async (form, way) => {
      const { machine, back, raw, later } = await laterCopy(form, way)
      back.link.drop()
      expect(await back.settled(later)).toBe("nak")
      back.harness("writes its row")
      expect(await back.settled(back.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(1)
      expect(await outcomes(machine)).toEqual(["conversation"])
      expect(back.dispatch.replies).toEqual([])
    },
  )

  test.each([...FORMS])(
    "a Retry that waits at the bridge %s is withdrawn by a Stop while its first attempt is with Claude Code",
    async (form) => {
      const { machine, process, again: first } = await waitingOnce(form, true)
      await process.link.lose("given")
      expect(await process.settled(first)).toBe("nak")
      process.harness("has not written it")
      const mail = personMail({ attempt: 2 })
      storesFor(form, machine, mail)
      const retry = process.relay(mail, 20)
      await until("the bridge to get the Retry", () => process.link.copies() === 2)
      expect(await process.stop()).toEqual([MESSAGE])
      expect(await process.settled(retry)).toBe("done")
      expect(await machine.shown()).toBe(0)
      expect(await outcomes(machine)).toEqual(["withdrawn"])
      expect(process.dispatch.replies).toEqual([])
    },
  )

  test.each([...FORMS])(
    "a message that went to the bridge %s, and whose line is written while the plugin reads the body for a second copy, shows once",
    async (form) => {
      const { machine, process, raw, again, goOn } = await comingAgain(form, "reads its whole body")
      process.harness("writes its row")
      await process.link.echo()
      goOn()
      expect(await process.settled(again)).toBe("nak")
      expect(await process.settled(process.relay(raw))).toBe("done")
      expect(await machine.shown("")).toBe(1)
      expect(await outcomes(machine)).toEqual(["conversation"])
      expect(process.dispatch.replies).toEqual([])
    },
  )
})

describe("a withdrawal that was saved and never told is told at the next start", () => {
  const toldAndSaved = (machine: Machine) =>
    until(
      "the person to be told, and that to be saved",
      async () => (await machine.outcome()) === "stop-not-known",
    )

  test.each(EACH_RETURN)("on %s, after %s, once, and the message stays away", async (host, way) => {
    const raw = personMail()
    const { machine, process } = await withdrawn(host, raw, "up")
    expect(process.dispatch.replies).toEqual([])
    const back = await comeBack(way, host, machine, process)
    await toldAndSaved(machine)
    expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED)])
    await staysAway(machine, back, raw, "stop-not-known")

    const third = await restart(host, machine, back)
    expect(await third.settled(third.relay(raw))).toBe("done")
    expect(third.dispatch.reads).toEqual([])
    expect(third.dispatch.replies).toEqual([])
  })

  test.each(HOSTS)("on %s, at the comment that a direct post is", async (host) => {
    const raw = personMail({ post: true })
    const { machine, process } = await withdrawn(host, raw, "up", true)
    const back = await restart(host, machine, process)
    await toldAndSaved(machine)
    expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED, true)])
    await staysAway(machine, back, raw, "stop-not-known")
  })

  test("with the words for a command, which goes as a new message", async () => {
    const raw = personMail({ body: "/review the plan" })
    const machine = await new Machine().create()
    await machine.begun(raw, "withdrawn")
    machine.dispatch.storesAccepted(raw)
    const process = await claudeProcess("a terminal", machine)
    await toldAndSaved(machine)
    expect(process.dispatch.replies).toEqual([notice(STOP_NOT_SAVED_COMMAND)])
  })

  test("at a later heartbeat if Dispatch does not answer at the start", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    await machine.begun(raw, "withdrawn")
    machine.dispatch.storesAccepted(raw)
    machine.dispatch.silent = true
    const process = await claudeProcess("a terminal", machine, { heartbeatMs: 25 })
    await until("Dispatch to be asked again", () => process.dispatch.reads.length > 1)
    expect(process.dispatch.replies).toEqual([])
    expect(await machine.outcome()).toBe("withdrawn")

    machine.dispatch.silent = false
    await toldAndSaved(machine)
    expect(process.dispatch.replies).toEqual([notice(STOP_NOT_SAVED)])
  })

  test("and not where Dispatch shows the withdrawal", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    await machine.begun(raw, "withdrawn")
    machine.dispatch.storesAccepted(raw)
    machine.dispatch.takesStop([MESSAGE])
    const process = await claudeProcess("a terminal", machine, { heartbeatMs: 25 })
    await until("Dispatch to be asked", () => process.dispatch.reads.length > 0)
    expect(await process.settled(process.relay(raw))).toBe("done")
    expect(process.dispatch.reads).toHaveLength(1)
    expect(process.dispatch.replies).toEqual([])
    expect(await machine.outcome()).toBe("withdrawn")
  })

  test("and only saved where the person was told before the process ended", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    await machine.begun(raw, "withdrawn")
    machine.dispatch.storesAccepted(raw)
    machine.dispatch.storesFailed(raw, STOP_NOT_SAVED)
    const process = await claudeProcess("a terminal", machine)
    await toldAndSaved(machine)
    expect(process.dispatch.replies).toEqual([])
  })
})

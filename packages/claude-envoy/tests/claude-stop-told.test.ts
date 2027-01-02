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

async function restart(machine: Machine, process: ClaudeProcess) {
  await process.kill()
  machine.dispatch = new RecordedDispatch(machine.dispatch)
  return await claudeProcess(machine)
}

async function comeBack(way: Return, machine: Machine, process: ClaudeProcess) {
  if (way === "the process is killed") return await restart(machine, process)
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

async function withdrawn(raw: string, store: "up" | "down", post = false) {
  const machine = await new Machine().create()
  machine.dispatch.stores(raw)
  const process = await claudeProcess(machine)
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
  readonly where: string
  readonly harness: Harness
  readonly waiting: (process: ClaudeProcess, machine: Machine) => number | Promise<number>
  readonly holdsReads?: true
  readonly lines: number
}
const BUSY_REPLIES: readonly BusyReply[] = [
  {
    where: "the plugin still holds both",
    harness: "has not written it",
    waiting: (process, machine) => (process.holds() ? 1 + machine.dispatch.reads.length : 0),
    holdsReads: true,
    lines: 0,
  },
  {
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
  const { harness, waiting } = place
  const machine = await new Machine().create()
  const process = await claudeProcess(machine)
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
  test.each(RETURNS)(
    "on a terminal, a message that Claude Code had not written stays away after %s, and a Retry shows once",
    async (way) => {
      const raw = personMail()
      const { machine, process } = await withdrawn(raw, "down")
      const back = await comeBack(way, machine, process)
      await staysAway(machine, back, raw, "stop-not-known")
      await retryReachesOnce(machine, back)
      expect(process.dispatch.replies).toEqual([notice(STOP_NOT_SAVED)])
      if (back !== process) expect(back.dispatch.replies).toEqual([])
    },
  )

  test.each([
    ["before", "stays away", 0],
    ["after", "shows once", 1],
  ] as const)(
    "on a terminal, a Retry that Dispatch made %s the Stop of its first attempt %s, also where its accept gets no answer",
    async (order, _, shown) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(machine, { clockOffset: () => -HOUR })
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

  test.each(
    BUSY_REPLIES.flatMap((place) =>
      ORDERS.map((modes) => [...modes, place.where, place, modes] as const),
    ),
  )(
    "on a terminal, a Stop behind one busy reply of a message sent as %s and again as %s says what became of it, where %s",
    async (_first, _second, _where, place, modes) => {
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

      const back = await restart(machine, process)
      for (const [index, mail] of mails.entries()) {
        expect(await back.settled(back.relay(mail, index + 1))).toBe("done")
      }
      expect(await machine.shown()).toBe(place.lines)
      expect([...process.prompts, ...back.prompts]).toEqual([])
    },
  )

  test.each(
    TAKEN_BACK.flatMap((place) => ORDERS.map((modes) => [...modes, place, modes] as const)),
  )(
    "on a terminal, a first attempt sent as %s that a Stop took back with its Retry as %s is not told of again after a restart, and stays withdrawn",
    async (_first, _second, place, modes) => {
      const { machine, process, mails, answerReads } = await bothWait(place, modes)
      machine.dispatch.takesStop(await process.stop())
      answerReads()
      await told(process, STOP_WITHDREW)

      const back = await restart(machine, process)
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

  test.each(TAKEN_BACK)(
    "on a terminal, a Stop that Dispatch was away for is told of at the next start, once, and the first attempt as withdrawn",
    async (place) => {
      const { machine, process, mails, answerReads } = await bothWait(place, ORDERS[0])
      machine.dispatch.refusesReplies = { status: 503, code: "UNAVAILABLE" }
      expect(await process.stop()).toEqual([MESSAGE])
      answerReads()
      await until("Dispatch to refuse the notice", () => machine.dispatch.refusedReplies.length > 0)

      const back = await restart(machine, process)
      await until("both attempts to be told of", () => back.dispatch.replies.length === 2)
      expect(toldOf(back)).toEqual([
        [1, STOP_WITHDREW],
        [2, STOP_NOT_SAVED],
      ])

      const third = await restart(machine, back)
      await until("the first attempt to be read at Dispatch", () => third.dispatch.reads.length > 0)
      for (const [index, mail] of mails.entries()) {
        expect(await third.settled(third.relay(mail, index + 1))).toBe("done")
      }
      expect(third.dispatch.replies).toEqual([])
      expect(await machine.shown()).toBe(0)
    },
  )

  test("on a terminal, a Stop that takes a message back tells of that attempt, and the answer to it as a side question stays", async () => {
    const machine = await new Machine().create()
    const process = await claudeProcess(machine)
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
    const process = await claudeProcess(machine)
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

    const back = await restart(machine, process)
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
      const back = when === "after a restart" ? await restart(machine, process) : process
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
    const back = await restart(machine, process)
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
      const process = await claudeProcess(machine)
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

  test.each(RETURNS)(
    "on a terminal, a direct post that was told as not known stays away after %s with no second accept, and a Retry shows once",
    async (way) => {
      const raw = personMail({ post: true })
      const { machine, process } = await withdrawn(raw, "down", true)
      const accepted = [`${MESSAGE}#1`]
      expect(process.dispatch.accepts).toEqual(accepted)
      const back = await comeBack(way, machine, process)
      await staysAway(machine, back, raw, "stop-not-known")
      expect(back.dispatch.accepts).toEqual(back === process ? accepted : [])
      await retryReachesOnce(machine, back, true)
      expect(process.dispatch.replies).toEqual([notice(STOP_NOT_SAVED, true)])
    },
  )

  test.each(["message", "direct post"] as const)(
    "on a terminal, a %s whose accept Dispatch refuses as withdrawn ends in the records, and the next start asks nothing",
    async (kind) => {
      const post = kind === "direct post"
      const raw = personMail({ post })
      const machine = await new Machine().create()
      machine.dispatch.refusesWithdrawn = true
      machine.dispatch.stores(raw)
      machine.dispatch.takesStop([MESSAGE])
      const process = await claudeProcess(machine)
      await staysAway(machine, process, raw, "withdrawn")
      expect(process.dispatch.accepts).toEqual([`${MESSAGE}#1`])

      const back = await restart(machine, process)
      await staysAway(machine, back, raw, "withdrawn")
      expect(back.dispatch.accepts).toEqual([])
      expect(back.dispatch.reads).toEqual([])
      expect([...process.dispatch.replies, ...back.dispatch.replies]).toEqual([])
      await retryReachesOnce(machine, back, post)
    },
  )

  test.each(RETURNS)(
    "on a terminal, a message that Claude Code already had stays away after %s, and a Retry shows once",
    async (way) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(machine)
      process.harness("took it and lost its row")
      process.relay(raw)
      await until("Claude Code to hold the message", process.holds)
      process.refuses("saves")
      expect(await process.stop()).toEqual([])
      await told(process, CLAUDE_STOP_NOT_KNOWN)

      const back = await comeBack(way, machine, process)
      expect(await machine.outcome()).toBeUndefined()
      await staysAway(machine, back, raw, "stop-not-known")
      await retryReachesOnce(machine, back)
      expect(process.dispatch.replies).toHaveLength(1)
      if (back !== process) expect(back.dispatch.replies).toEqual([])
    },
  )

  test.each(RETURNS)(
    "on a terminal, a message told before Dispatch was asked to accept it stays away after %s, and a Retry shows once",
    async (way) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(machine)
      process.refuses("everything")
      process.relay(raw)
      await settled()
      expect(await process.stop()).toEqual([])
      await told(process, STOP_NOT_SAVED)
      expect(process.dispatch.accepts).toEqual([])

      const back = await comeBack(way, machine, process)
      await staysAway(machine, back, raw, "stop-not-known")
      await retryReachesOnce(machine, back)
    },
  )

  test.each(STOP_NOTICES.map((text, index) => [index, text] as const))(
    "on a terminal, an attempt that failed with notice %i of a Stop stays away: %s",
    async (_, text) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.storesFailed(raw, text)
      const process = await claudeProcess(machine)
      await staysAway(machine, process, raw, "stop-not-known")
      expect(process.dispatch.replies).toEqual([])
    },
  )

  test.each([
    ["waits", "ACCEPT_SUPERSEDED"],
    ["was accepted", "ACCEPT_ALREADY_ACCEPTED"],
  ] as const)(
    "on a terminal, a message that was told stays away while its Retry %s, for which Dispatch refuses it with %s",
    async (_, code) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.storesFailed(raw, STOP_NOT_SAVED)
      const later = personMail({ attempt: 2 })
      if (code === "ACCEPT_SUPERSEDED") machine.dispatch.stores(later)
      else machine.dispatch.storesAccepted(later)
      const process = await claudeProcess(machine)
      await staysAway(machine, process, raw, "stop-not-known")
      await retryReachesOnce(machine, process)
    },
  )

  test.each([
    ["failed for another reason", "the listener did not take the message", false],
    ["failed for another reason before its Retry", "superseded by a retry", true],
    ["was superseded and never told", undefined, true],
  ] as const)(
    "on a terminal, an attempt that %s still shows its card",
    async (_, error, retried) => {
      const raw = personMail()
      const machine = await new Machine().create()
      if (error === undefined) machine.dispatch.stores(raw)
      else machine.dispatch.storesFailed(raw, error)
      if (retried) machine.dispatch.stores(personMail({ attempt: 2 }))
      const process = await claudeProcess(machine)
      expect(await process.settled(process.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(1)
      expect(await machine.outcome()).toBe("conversation")
    },
  )

  test("on a terminal, a first delivery that Dispatch accepts asks Dispatch for nothing more", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    machine.dispatch.stores(raw)
    const process = await claudeProcess(machine)
    expect(await process.settled(process.relay(raw))).toBe("done")
    expect(await machine.shown()).toBe(1)
    expect(process.dispatch.accepts).toEqual([`${MESSAGE}#1`])
    expect(process.dispatch.reads).toEqual([])
  })

  test.each(["whose attempt is on record", "whose accept is refused"] as const)(
    "on a terminal, a message %s goes back each time while Dispatch does not say what its person was told",
    async (when) => {
      const raw = personMail()
      const machine = await new Machine().create()
      if (when === "whose attempt is on record") await machine.begun(raw)
      machine.dispatch.storesFailed(raw, STOP_NOT_SAVED)
      machine.dispatch.silent = true
      const process = await claudeProcess(machine)
      for (let time = 0; time < 4; time += 1) {
        expect(await process.settled(process.relay(raw))).toBe("nak")
      }
      expect(await machine.shown("ship the release")).toBe(0)
      expect(await machine.outcome()).toBeUndefined()

      machine.dispatch.silent = false
      await staysAway(machine, process, raw, "stop-not-known")
    },
  )

  test("on a terminal, messages that go back while Dispatch refuses the sign-in of the session leave one line in the log", async () => {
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
      const claude = await claudeProcess(machine)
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
  })

  test.each([
    ["whose attempt is on record", { status: 403, code: "FORBIDDEN" }],
    ["whose accept is refused", { status: 404, code: "MESSAGE_NOT_FOUND" }],
  ] as const)(
    "on a terminal, a message %s neither shows nor runs where Dispatch refuses to say what its person was told, and the agent hears so after the last try",
    async (when, refusal) => {
      const raw = personMail()
      const machine = await new Machine().create()
      if (when === "whose attempt is on record") await machine.begun(raw)
      machine.dispatch.storesFailed(raw, STOP_NOT_SAVED)
      machine.dispatch.refusesReads = refusal
      const process = await claudeProcess(machine)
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

  test("on a terminal, a Stop reaches a message while Dispatch is asked what its person was told", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    await machine.begun(raw)
    machine.dispatch.storesAccepted(raw)
    const asking = Promise.withResolvers<void>()
    machine.dispatch.readsWaitFor = asking.promise
    const process = await claudeProcess(machine)
    const reply = process.relay(raw)
    await until("Dispatch to be asked", () => process.dispatch.reads.length > 0)
    expect(await process.stop()).toEqual([MESSAGE])
    machine.dispatch.silent = true
    asking.resolve()
    expect(await process.settled(reply)).toBe("done")
    expect(await machine.outcome()).toBe("withdrawn")
    expect(await machine.shown()).toBe(0)
  })

  test("on a terminal, a message that Dispatch shows as withdrawn stays away where the records lost that", async () => {
    const raw = personMail()
    const { machine, process } = await withdrawn(raw, "up")
    machine.dispatch.takesStop([MESSAGE])
    await process.kill()
    await machine.forgetOutcomes()
    const back = await restart(machine, process)
    expect(await machine.outcome()).toBeUndefined()
    await staysAway(machine, back, raw, "withdrawn")
    expect(back.dispatch.replies).toEqual([])
    await retryReachesOnce(machine, back)
  })

  test("on a terminal, a message whose row is in the conversation is handled, whatever Dispatch says", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    machine.dispatch.stores(raw)
    const process = await claudeProcess(machine)
    process.harness("took it and lost its row")
    process.relay(raw)
    await until("Claude Code to hold the message", process.holds)
    process.refuses("saves")
    await process.stop()
    await told(process, CLAUDE_STOP_NOT_KNOWN)
    await process.writeLostRow()

    const back = await restart(machine, process)
    expect(await back.settled(back.relay(raw))).toBe("done")
    expect(await machine.shown()).toBe(1)
    expect(await machine.outcome()).toBe("conversation")
    expect(back.dispatch.reads).toEqual([])
  })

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
      const process = await claudeProcess(machine)
      await staysAway(machine, process, raw, "stop-not-known")
      expect(process.ran).toEqual([])
      expect(process.dispatch.replies).toEqual([])
    },
  )
})

interface Place {
  readonly where: string
  readonly reach: (process: ClaudeProcess, raw: string) => Promise<string | undefined>
  readonly outcome: "conversation" | "stop-not-known"
}
const PLACES: readonly Place[] = [
  {
    where: "waits in Envoy",
    reach: async () => undefined,
    outcome: "conversation",
  },
  {
    where: "is in the conversation, while its record is not saved yet",
    async reach(process, raw) {
      process.harness("wrote it and has not named its row")
      const reply = process.relay(raw)
      await until("Claude Code to write the message", process.holds)
      return reply
    },
    outcome: "stop-not-known",
  },
  {
    where: "is in the conversation",
    async reach(process, raw) {
      const reply = process.relay(raw)
      expect(await process.settled(reply)).toBe("done")
      return reply
    },
    outcome: "conversation",
  },
]

describe("a Stop names a message by where it is, and only once that is saved", () => {
  test.each(PLACES.map((place) => [place.where, place] as const))(
    "on a terminal, a message that %s",
    async (_, { reach, outcome }) => {
      const raw = personMail()
      const machine = await new Machine().create()
      machine.dispatch.stores(raw)
      const process = await claudeProcess(machine)
      const reply = await reach(process, raw)
      expect(await process.stop()).toEqual([])
      process.harness("writes its row")
      process.startTurn()
      if (reply !== undefined) expect(await process.settled(reply)).toBe("done")
      expect(await process.settled(process.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(1)
      expect(await machine.outcome()).toBe(outcome)

      const back = await restart(machine, process)
      expect(await back.settled(back.relay(raw))).toBe("done")
      expect(await machine.shown()).toBe(1)
      const notices = outcome === "stop-not-known" ? [notice(CLAUDE_STOP_NOT_KNOWN)] : []
      expect([...process.dispatch.replies, ...back.dispatch.replies]).toEqual(notices)
    },
  )

  test("a Stop names no message while the session has no records open", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    machine.dispatch.stores(raw)
    const process = await claudeProcess(machine)
    process.harness("has not written it")
    process.relay(raw)
    await until("Claude Code to hold the message", process.holds)
    await process.leaveWithoutRecords()
    expect(await process.stop()).toEqual([])
    expect(await machine.shown()).toBe(0)
  })
})

describe("a Stop of a message that an earlier process took, and whose row is missing", () => {
  async function givenAndKilled(machine: Machine, raw: string) {
    machine.dispatch.stores(raw)
    const process = await claudeProcess(machine)
    process.harness("took it and lost its row")
    process.relay(raw)
    await until("Claude Code to hold the message", process.holds)
    return await restart(machine, process)
  }

  async function onlyTaken(machine: Machine, raw: string) {
    await machine.begun(raw)
    machine.dispatch.storesAccepted(raw)
    return await claudeProcess(machine)
  }

  test.each(
    (["asks Dispatch about it", "has handed it to Claude Code"] as const).flatMap((moment) => [
      ["gave it to Claude Code", moment, "stop-not-known"] as const,
      ["did not give it to Claude Code", moment, "withdrawn"] as const,
    ]),
  )(
    "on a terminal, where that process %s and this one %s, ends as %s, and a Retry shows once",
    async (before, moment, outcome) => {
      const raw = personMail()
      const machine = await new Machine().create()
      const earlier = before === "gave it to Claude Code" ? givenAndKilled : onlyTaken
      const back = await earlier(machine, raw)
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

describe("a withdrawal that was saved and never told is told at the next start", () => {
  const toldAndSaved = (machine: Machine) =>
    until(
      "the person to be told, and that to be saved",
      async () => (await machine.outcome()) === "stop-not-known",
    )

  test.each(RETURNS)("on a terminal, after %s, once, and the message stays away", async (way) => {
    const raw = personMail()
    const { machine, process } = await withdrawn(raw, "up")
    expect(process.dispatch.replies).toEqual([])
    const back = await comeBack(way, machine, process)
    await toldAndSaved(machine)
    expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED)])
    await staysAway(machine, back, raw, "stop-not-known")

    const third = await restart(machine, back)
    expect(await third.settled(third.relay(raw))).toBe("done")
    expect(third.dispatch.reads).toEqual([])
    expect(third.dispatch.replies).toEqual([])
  })

  test("on a terminal, at the comment that a direct post is", async () => {
    const raw = personMail({ post: true })
    const { machine, process } = await withdrawn(raw, "up", true)
    const back = await restart(machine, process)
    await toldAndSaved(machine)
    expect(back.dispatch.replies).toEqual([notice(STOP_NOT_SAVED, true)])
    await staysAway(machine, back, raw, "stop-not-known")
  })

  test("with the words for a command, which goes as a new message", async () => {
    const raw = personMail({ body: "/review the plan" })
    const machine = await new Machine().create()
    await machine.begun(raw, "withdrawn")
    machine.dispatch.storesAccepted(raw)
    const process = await claudeProcess(machine)
    await toldAndSaved(machine)
    expect(process.dispatch.replies).toEqual([notice(STOP_NOT_SAVED_COMMAND)])
  })

  test("at a later heartbeat if Dispatch does not answer at the start", async () => {
    const raw = personMail()
    const machine = await new Machine().create()
    await machine.begun(raw, "withdrawn")
    machine.dispatch.storesAccepted(raw)
    machine.dispatch.silent = true
    const process = await claudeProcess(machine, { heartbeatMs: 25 })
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
    const process = await claudeProcess(machine, { heartbeatMs: 25 })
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
    const process = await claudeProcess(machine)
    await toldAndSaved(machine)
    expect(process.dispatch.replies).toEqual([])
  })
})

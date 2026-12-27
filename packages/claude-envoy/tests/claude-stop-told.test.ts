import { describe, expect, test } from "bun:test"
import {
  CLAUDE_STOP_NOT_KNOWN,
  STOP_NOT_SAVED,
  STOP_NOT_SAVED_COMMAND,
  STOP_NOTICES,
} from "@legion/pi-shared/stop-told"
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch"
import { until } from "@legion/test-fixtures/wait"
import { settled } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import {
  type ClaudeProcess,
  claudeProcess,
  HOSTS,
  type Host,
  MESSAGE,
  Machine,
  personMail,
} from "./stopped-session"

isolatePaneEnvironment()

/** The ways in which a session loses what its records' store never held. */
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

/** Relays the first attempt again, which ends with `outcome` and reaches nobody. */
async function staysAway(
  machine: Machine,
  process: ClaudeProcess,
  raw: string,
  outcome: "stop-not-known" | "withdrawn",
): Promise<void> {
  expect(await process.settled(process.relay(raw))).toBe("done")
  expect(await machine.shown()).toBe(0)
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

/** A process whose running turn a Stop ended while Claude Code had not written the person's message yet. */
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
      // Three failures of one message show it as a card, and an outage of Dispatch is none.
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

describe("a withdrawal that was saved and never told is told at the next start", () => {
  const toldAndSaved = (machine: Machine) =>
    until(
      "the person to be told, and that to be saved",
      async () => (await machine.outcome()) === "stop-not-known",
    )

  test.each(EACH_RETURN)(
    "on %s, after %s, once, and the message stays away",
    async (host, way) => {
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
    },
  )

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

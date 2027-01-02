import { expect, spyOn, test } from "bun:test"
import { lateCopy } from "@legion/test-fixtures/late-message"
import { until } from "@legion/test-fixtures/wait"
import { CommandAtWorkError } from "../src/command-starters"
import { otherProcess } from "./other-process"
import { isolatePaneEnvironment } from "./pane-environment"
import { claudeProcess, Machine, MESSAGE, personMail } from "./stopped-session"

isolatePaneEnvironment()

const RESULT = "the command's own result"
const LATER = personMail({ attempt: 7 }).replaceAll(MESSAGE, "77777777-7777-4777-8777-777777777777")

async function running() {
  const machine = await new Machine().create()
  const command = Promise.withResolvers<string>()
  const process = await claudeProcess("a terminal", machine, { command: () => command.promise })
  const raw = personMail({ body: "/cost", attempt: 1 })
  machine.dispatch.stores(raw)
  process.relay(raw)
  await until("the command to run", () => process.ran.length === 1)
  return { command, machine, process, raw }
}

type Running = Awaited<ReturnType<typeof running>>

async function comesAgain({ machine, process, raw }: Running): Promise<string> {
  machine.dispatch.stores(LATER)
  const again = process.relay(raw, 2)
  expect(await process.settled(process.relay(LATER, 3))).toBe("done")
  expect(process.ends(again)).toEqual([])
  expect(process.dispatch.replies).toEqual([])
  return again
}

async function answeredOnce({ machine, process }: Running, again: string): Promise<void> {
  expect(await process.settled(again)).toBe("done")
  expect(process.dispatch.replies).toEqual([
    expect.objectContaining({ body: expect.objectContaining({ body: RESULT }) }),
  ])
  expect(process.ran).toHaveLength(1)
  expect(await machine.outcome()).toBe("answered-command")
}

test("the result of a command that still runs when its session comes back is the person's only answer", async () => {
  const left = await running()
  await left.process.leaveAndReturn()
  const again = await comesAgain(left)
  left.command.resolve(RESULT)
  await answeredOnce(left, again)
})

test("a command that ends while another session is open is answered once", async () => {
  const left = await running()
  const { command, machine, process, raw } = left
  await process.leave()
  command.resolve(RESULT)
  await until("the result to be saved", async () => (await machine.outcome()) !== undefined)
  await process.comeBack()
  await answeredOnce(left, process.relay(raw, 2))
})

test("a Stop does not take back a command that runs on from before its session came back", async () => {
  const left = await running()
  await left.process.leaveAndReturn()
  const again = await comesAgain(left)
  expect(await left.process.stop()).toEqual([])
  left.command.resolve(RESULT)
  await answeredOnce(left, again)
})

test("while another terminal runs a command, each copy goes back, the log says once why and nobody is told anything, and once that terminal has ended the person hears once that the result is not known", async () => {
  const machine = await new Machine().create()
  const first = otherProcess()
  machine.startedBy = first.identity
  const raw = personMail({ body: "/cost", attempt: 1 })
  machine.dispatch.stores(raw)
  await machine.begun(raw, "queued", "started")
  const { dispatch, ran, relay, settled } = await claudeProcess("a terminal", machine)

  const logged: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    if (String(chunk).includes("went back to the listener")) logged.push(String(chunk))
    return true
  })
  const ends: string[] = []
  try {
    for (const copy of [raw, raw, lateCopy(raw), lateCopy(raw, { issueKey: "CORE-1" })]) {
      ends.push(await settled(relay(copy)))
    }
  } finally {
    stderr.mockRestore()
  }
  expect({ ends, logged, told: dispatch.replies, outcome: await machine.outcome() }).toEqual({
    ends: ["nak", "nak", "nak", "nak"],
    logged: [expect.stringContaining(`since ${new CommandAtWorkError().message}`)],
    told: [],
    outcome: undefined,
  })

  await first.end()
  expect(await settled(relay(raw))).toBe("done")
  expect(await settled(relay(raw, 2))).toBe("done")
  const notKnown = expect.stringContaining("its result is not known")
  expect(dispatch.replies).toEqual([
    expect.objectContaining({ body: expect.objectContaining({ body: notKnown }) }),
  ])
  expect(ran).toEqual([])
})

import { expect, test } from "bun:test"
import { until } from "@legion/test-fixtures/wait"
import { isolatePaneEnvironment } from "./pane-environment"
import { claudeProcess, Machine, MESSAGE, personMail, SESSION } from "./stopped-session"

isolatePaneEnvironment()

const RESULT = "the command's own result"
const MAY_HAVE_RUN = "This command did not run now. It may have run before. Send it again to run it."
const LATER = personMail({ attempt: 7 }).replaceAll(MESSAGE, "77777777-7777-4777-8777-777777777777")

async function running() {
  const machine = await new Machine().create()
  const command = Promise.withResolvers<string>()
  const process = await claudeProcess(machine, { command: () => command.promise })
  const raw = personMail({ body: "/cost", attempt: 1 })
  machine.dispatch.stores(raw)
  process.give(raw)
  await until("the command to run", () => process.ran.length === 1)
  return { command, machine, process, raw }
}

type Running = Awaited<ReturnType<typeof running>>

async function comesAgain({ machine, process, raw }: Running): Promise<string> {
  machine.dispatch.stores(LATER)
  const again = process.give(raw, 2)
  expect(await process.settled(process.give(LATER, 3))).toBe("handled")
  expect(process.answerTo(again)).toBeUndefined()
  expect(process.dispatch.replies).toEqual([])
  return again
}

async function answeredOnce({ machine, process }: Running): Promise<void> {
  expect(process.dispatch.replies).toEqual([
    expect.objectContaining({
      body: expect.objectContaining({
        actor: { kind: "session", id: SESSION },
        body: RESULT,
        command_outcome: "ran",
      }),
    }),
  ])
  expect(process.ran).toHaveLength(1)
  expect(await machine.outcome()).toBe("answered-command")
}

test("the result of a command that still runs when its session comes back is the person's only answer", async () => {
  const left = await running()
  await left.process.leaveAndReturn()
  const again = await comesAgain(left)
  left.command.resolve(RESULT)
  expect(await left.process.settled(again)).toBe("handled")
  await answeredOnce(left)
})

test("a command that ends while another session is open is answered once", async () => {
  const left = await running()
  const { command, machine, process, raw } = left
  await process.leave()
  command.resolve(RESULT)
  await until("the result to be saved", async () => (await machine.outcome()) !== undefined)
  await answeredOnce(left)
  await process.comeBack()
  expect(await process.settled(process.give(raw, 2))).toBe("handled-before")
  await answeredOnce(left)
})

test("a Stop does not take back a command that runs on from before its session came back", async () => {
  const left = await running()
  await left.process.leaveAndReturn()
  const again = await comesAgain(left)
  expect(await left.process.stop()).toEqual([])
  left.command.resolve(RESULT)
  expect(await left.process.settled(again)).toBe("handled")
  await answeredOnce(left)
})

test("a command whose process ended with its session left is not run again, and its person hears that it may have run", async () => {
  const { machine, process, raw } = await running()
  await process.leave()
  await process.kill()
  const next = await claudeProcess(machine, { command: async () => "the output of a second run" })
  expect(await next.settled(next.give(raw, 2))).toBe("handled")
  await until("the person to be answered", () => next.dispatch.replies.length > 0)
  expect(next.ran).toEqual([])
  expect(next.dispatch.replies).toEqual([
    expect.objectContaining({ body: expect.objectContaining({ body: MAY_HAVE_RUN }) }),
  ])
})

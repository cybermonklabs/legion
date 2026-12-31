import { expect, spyOn, test } from "bun:test"
import { TakeUnansweredError } from "@legion/pi-shared/accept-user-turn"
import { processIdentity, psReads } from "../src/codex/codex-process-reads"
import { commandStarters } from "../src/command-starters"
import { processReads } from "../src/session-identity"
import { otherProcess } from "./other-process"

const { own, refuseAtWork } = commandStarters

test("a start names the process that saves it, and that process's own start is refused to no copy", async () => {
  const identity = processIdentity(process.pid)
  expect(await own()).toEqual(identity)
  expect(await refuseAtWork(identity)).toBeUndefined()
})

test("a copy is refused only while the process that started its command lives", async () => {
  const { identity, end } = otherProcess()
  await expect(refuseAtWork(identity)).rejects.toThrow(TakeUnansweredError)
  expect(await refuseAtWork({ ...identity, started: "of an earlier process" })).toBeUndefined()
  await end()
  expect(await refuseAtWork(identity)).toBeUndefined()
})

test("a process whose start cannot be read is named by no start and refuses no copy", async () => {
  const { identity } = otherProcess()
  const reads = { ...processReads }
  const ps = spyOn(psReads, "spawn").mockImplementation(() => {
    throw new Error("this machine has no ps")
  })
  Object.assign(processReads, { hasProc: false, proc: "/no-proc" })
  try {
    expect(await own()).toBeUndefined()
    expect(await refuseAtWork(identity)).toBeUndefined()
  } finally {
    Object.assign(processReads, reads)
    ps.mockRestore()
  }
})

import { expect, test } from "bun:test"
import type { AgentStreamPlanEntry, AgentStreamSubagent } from "@legion/contracts"
import { Subagents, WORK_ROWS_MAX, WorkHold } from "../src/agent-work"

function held() {
  const sent: string[] = []
  const hold = new WorkHold((plan, subagents) => {
    sent.push([...plan.map(({ content }) => content), ...subagents.map(({ id }) => id)].join(","))
  })
  const plan = (content: string): readonly AgentStreamPlanEntry[] => [
    { content, status: "pending" },
  ]
  const row = (id: string): readonly AgentStreamSubagent[] => [{ id, state: "running", title: id }]
  return { hold, plan, row, sent }
}

test("the lists wait while any read holds them, and go out once, as they stand, when the last read lets go", () => {
  const { hold, plan, row, sent } = held()
  hold.publish(plan("live"), [])
  expect(sent).toEqual(["live"])
  const parent = hold.hold()
  const child = hold.hold()
  hold.publish(plan("first"), [])
  hold.publish(plan("second"), row("a"))
  parent()
  expect(sent).toEqual(["live"])
  parent()
  expect(sent).toEqual(["live"])
  child()
  expect(sent).toEqual(["live", "second,a"])
  child()
  hold.publish(plan("after"), [])
  expect(sent).toEqual(["live", "second,a", "after"])
})

test("a read from before a restart neither holds the lists nor lets go of a newer read, and release lets go of every read", () => {
  const { hold, plan, sent } = held()
  const stale = hold.hold()
  const current = hold.restart()
  hold.publish(plan("held"), [])
  current()
  expect(sent).toEqual(["held"])
  const next = hold.hold()
  hold.publish(plan("later"), [])
  stale()
  expect(sent).toEqual(["held"])
  next()
  expect(sent).toEqual(["held", "later"])

  hold.hold()
  const other = hold.hold()
  hold.publish(plan("again"), [])
  hold.release()
  expect(sent).toEqual(["held", "later", "again"])
  other()
  hold.publish(plan("free"), [])
  expect(sent).toEqual(["held", "later", "again", "free"])
})

test("a row from before the host started that leaves with no end comes back with an end its own record dates in the current turn, and an end dated in an earlier turn brings back no row and drops none", () => {
  const rows = new Subagents(1_000)
  rows.turnStarted(100)
  rows.start("early", { at: 110, title: "early" })
  rows.start("idle", { at: 120, title: "idle" })
  rows.turnEnded(200)
  rows.turnStarted(300)
  expect(rows.list()).toEqual([])
  expect(rows.unended()).toEqual(["early", "idle"])
  const ids = Array.from({ length: WORK_ROWS_MAX }, (_, index) => `row-${index}`)
  for (const [index, id] of ids.entries()) rows.start(id, { at: 310 + index, title: id })
  expect(rows.end("early", "completed", 150)).toBe(false)
  expect(rows.list().map(({ id }) => id)).toEqual(ids)
  expect(rows.unended()).toEqual(["idle"])
  expect(rows.end("idle", "failed", 250)).toBe(true)
  expect(rows.list().at(-1)).toEqual({
    endedAt: 250,
    id: "idle",
    startedAt: 120,
    state: "failed",
    title: "idle",
  })
  expect(rows.list()).toHaveLength(WORK_ROWS_MAX)
  expect(rows.unended()).toEqual([])
})

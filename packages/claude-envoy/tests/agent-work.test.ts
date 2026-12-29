import { expect, test } from "bun:test"
import type { AgentStreamPlanEntry, AgentStreamSubagent } from "@legion/contracts"
import { WorkHold } from "../src/agent-work"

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

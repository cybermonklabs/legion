import { expect, test } from "bun:test"
import { WORK_ROWS_MAX } from "../src/agent-work"
import { ChildFollowers } from "../src/child-followers"

function followers() {
  const opened: string[] = []
  const stopped: string[] = []
  const set = new ChildFollowers((id) => {
    opened.push(id)
    return { stop: () => stopped.push(id) }
  })
  return { opened, set, stopped }
}

test("following a list opens a follower for each new id, keeps the ones still listed and stops the ones that left", () => {
  const { opened, set, stopped } = followers()
  set.follow(["a", "b"])
  expect(opened).toEqual(["a", "b"])
  set.follow(["b", "c"])
  expect(opened).toEqual(["a", "b", "c"])
  expect(stopped).toEqual(["a"])
  expect(set.following()).toEqual(["b", "c"])
  set.follow([])
  expect(stopped).toEqual(["a", "b", "c"])
  expect(set.following()).toEqual([])
})

test("no more followers than the rows a list keeps, taken in the list's order", () => {
  const { opened, set } = followers()
  const ids = Array.from({ length: WORK_ROWS_MAX + 3 }, (_, index) => `child-${index}`)
  set.follow(ids)
  expect(opened).toEqual(ids.slice(0, WORK_ROWS_MAX))
  set.follow(ids.slice(3))
  expect(set.following()).toEqual(ids.slice(3, WORK_ROWS_MAX + 3))
})

test("stopping stops every follower, and a later list opens them again", () => {
  const { opened, set, stopped } = followers()
  set.follow(["a", "b"])
  set.stop()
  expect(stopped).toEqual(["a", "b"])
  expect(set.following()).toEqual([])
  set.follow(["a"])
  expect(opened).toEqual(["a", "b", "a"])
})

import { expect, test } from "bun:test"
import { orderChildren } from "./order-children"

const walk = orderChildren()

test("no order of events loses, repeats, overtakes, denies or holds up a message on Codex", async () => {
  expect(await walk("./tests/codex-orders-walk.ts")).toEqual([])
}, 60_000)

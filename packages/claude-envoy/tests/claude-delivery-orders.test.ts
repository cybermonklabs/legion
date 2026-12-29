import { expect, test } from "bun:test"
import { orderChildren } from "./order-children"

const walk = orderChildren()

test.each(["a pod", "a terminal", "a newer terminal"])(
  "no order of events loses, repeats, overtakes, denies or holds up a message in Claude Code in %s",
  async (door) => {
    expect(await walk("./tests/claude-orders-walk.ts", { HOST_ORDER_DOOR: door })).toEqual([])
  },
  60_000,
)

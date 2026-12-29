import { expect, jest, test } from "bun:test"
import { faultsOf, orderPlan, walkOrders } from "@legion/pi-shared/test/delivery-orders"
import { codexHost } from "./order-codex"
import { orderIo } from "./order-io"

const { one, isWide, orders } = orderPlan(codexHost, process.env)

test("no order of events loses, repeats, overtakes, denies or holds up a message on Codex", async () => {
  jest.useFakeTimers()
  try {
    if (one !== undefined) {
      orderIo.say = (line) => console.log(`  ${line.trimEnd()}`)
      expect(await faultsOf(codexHost, one, console.log)).toEqual([])
      return
    }
    const walk = await walkOrders(codexHost, orders)
    if (isWide) console.log(`WALK ${JSON.stringify({ ...walk, faults: walk.faults.entries() })}`)
    expect(walk.unstable).toEqual([])
    expect(walk.faults.lines()).toEqual([])
  } finally {
    jest.useRealTimers()
  }
})

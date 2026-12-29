import { expect, jest, test } from "bun:test"
import {
  faultsOf,
  type OrderHost,
  orderPlan,
  walkOrders,
} from "@legion/pi-shared/test/delivery-orders"
import { claudeNewerTerminalHost, claudePodHost, claudeTerminalHost } from "./order-claude"
import { orderIo } from "./order-io"

const HOSTS: Readonly<Record<string, OrderHost>> = {
  "a pod": claudePodHost,
  "a terminal": claudeTerminalHost,
  "a newer terminal": claudeNewerTerminalHost,
}
const host = HOSTS[process.env["HOST_ORDER_DOOR"] ?? ""] ?? claudePodHost
const { one, isWide, orders } = orderPlan(host, process.env)

test("no order of events loses, repeats, overtakes, denies or holds up a message in Claude Code", async () => {
  jest.useFakeTimers()
  try {
    if (one !== undefined) {
      orderIo.say = (line) => console.log(`  ${line.trimEnd()}`)
      expect(await faultsOf(host, one, console.log)).toEqual([])
      return
    }
    const walk = await walkOrders(host, orders)
    if (isWide) console.log(`WALK ${JSON.stringify({ ...walk, faults: walk.faults.entries() })}`)
    expect(walk.unstable).toEqual([])
    expect(walk.faults.lines()).toEqual([])
  } finally {
    jest.useRealTimers()
  }
})

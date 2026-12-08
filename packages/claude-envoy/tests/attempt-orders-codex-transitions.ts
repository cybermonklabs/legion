/**
 * CI's attempt-orders job runs this file explicitly; its name keeps it out of normal Bun discovery.
 * One test runs the shard's transition cover and seeded full orders through the existing driver.
 * Every failure names the model order, its replay call and the requests Dispatch received.
 */
import { afterEach, test } from "bun:test"
import { messageFor } from "@legion/envoy-client/errors"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import {
  orderCover,
  orderSeed,
  orderShard,
  shardPlan,
} from "@legion/pi-shared/test/attempt-order-shards"
import {
  type AttemptKind,
  formatSelectedOrder,
  ordersFor,
  runOrder,
} from "@legion/pi-shared/test/attempt-orders"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { CODEX_ORDER_VARIANTS, CodexOrderDriver } from "./attempt-orders-codex-driver"

/**
 * Each variant's count of seeded random orders: 8% of its transition cover's orders at the model
 * of b122697d (5 718 and 851), rounded down to tens. A random order is a full one, on average
 * 1.00 and 1.16 times as long as the variant's cover orders there, so the seeded orders add about
 * 7.9% to the cover's steps, under the tenth of its time they may add.
 */
const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 450, command: 60 }

// The attempt owner's records are this process's, and `bun test` runs every row in one process.
afterEach(resetUserTurnAcceptsForTests)

const shard = orderShard()
const seed = orderSeed()
const cover = orderCover()
const stateDirectories = temporaryDirectories("codex-attempt-transitions-")

test("Codex attempt-order transition cover and seeded orders", async () => {
  for (const variant of CODEX_ORDER_VARIANTS) {
    const plan = shardPlan(
      ordersFor(variant.host, variant.kind, variant.mode),
      shard,
      { seed, count: RANDOM_ORDERS[variant.kind] },
      cover,
    )
    console.log(plan.summary)
    for (const held of plan.orders) {
      let driver: CodexOrderDriver | undefined
      try {
        driver = await CodexOrderDriver.start(variant, stateDirectories())
        await runOrder(held.order, driver)
      } catch (error) {
        throw new Error(
          `${formatSelectedOrder(held.selection, held.index)}\n${messageFor(error)}\nDispatch received ${driver?.posted() ?? "no driver started"}`,
          { cause: error },
        )
      }
    }
    console.log(`Completed ${plan.orders.length} orders for codex/${variant.kind}/${variant.mode}`)
  }
})

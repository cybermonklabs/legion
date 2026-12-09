/**
 * CI's attempt-orders job runs this file explicitly; its name keeps it out of normal Bun discovery.
 * One test runs the shard's transition cover and seeded full orders through the existing driver.
 * Every failure names the model order, its replay call and the requests Dispatch received.
 */
import { afterEach, test } from "bun:test"
import { mkdirSync, rmSync } from "node:fs"
import { join } from "node:path"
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
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { CODEX_ORDER_VARIANTS, CodexOrderDriver } from "./attempt-orders-codex-driver"

/**
 * Each variant's fixed count of seeded random orders. The seeded orders may add a tenth of the
 * cover's time. Each variant's last line prints the milliseconds its cover orders and its seeded
 * orders took, so a reader can compare them with that tenth; nothing enforces the bound
 * (.github/ci-notes/ci.md#the-attempt-order-covers-each-hosts-shards-one-leg-each gives the
 * readings).
 */
const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 450, command: 60 }

// The attempt owner's records are this process's, and `bun test` runs every row in one process.
afterEach(resetUserTurnAcceptsForTests)

const shard = orderShard()
const seed = orderSeed()
const cover = orderCover()
const directory = join(temporaryDirectory("codex-attempt-transitions-"), "order")

test("Codex attempt-order transition cover and seeded orders", async () => {
  for (const variant of CODEX_ORDER_VARIANTS) {
    const plan = shardPlan(
      ordersFor(variant.host, variant.kind, variant.mode),
      shard,
      { seed, count: RANDOM_ORDERS[variant.kind] },
      cover,
    )
    console.log(plan.summary)
    const spent = { cover: { orders: 0, ms: 0 }, seeded: { orders: 0, ms: 0 } }
    for (const held of plan.orders) {
      const started = performance.now()
      let driver: CodexOrderDriver | undefined
      mkdirSync(directory)
      try {
        driver = await CodexOrderDriver.start(variant, directory)
        await runOrder(held.order, driver)
      } catch (error) {
        throw new Error(
          `${formatSelectedOrder(held.selection, held.index)}\n${messageFor(error)}\nDispatch received ${driver?.posted() ?? "no driver started"}`,
          { cause: error },
        )
      } finally {
        rmSync(directory, { recursive: true, force: true })
      }
      const tally = held.selection.selection === "random" ? spent.seeded : spent.cover
      tally.orders++
      tally.ms += performance.now() - started
    }
    console.log(
      `Completed ${plan.orders.length} orders for codex/${variant.kind}/${variant.mode}: ${spent.cover.orders} transition-cover orders in ${Math.round(spent.cover.ms)} ms, ${spent.seeded.orders} seeded orders in ${Math.round(spent.seeded.ms)} ms`,
    )
  }
})

/**
 * Bazel's Codex order target (BUILD.bazel's bun_test_orders_codex_0) runs this file explicitly,
 * through package.json's test:orders:codex; its name keeps it out of normal Bun discovery. One
 * test runs the shard's orders of an eighth of each variant's transition cover and of its two
 * seeds' seeded full orders (`shardPlan`) through the existing driver.
 * Every failure names the model order, its replay call and the requests Dispatch received.
 */
import { afterEach, test } from "bun:test"
import { mkdirSync, rmSync } from "node:fs"
import { join } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import {
  formatShardOrder,
  orderDraw,
  orderSeed,
  orderShard,
  type ShardOrder,
  shardPlan,
} from "@legion/pi-shared/test/attempt-order-shards"
import { type AttemptKind, ordersFor, runOrder } from "@legion/pi-shared/test/attempt-orders"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import {
  CODEX_ORDER_VARIANTS,
  CodexOrderDriver,
  type CodexOrderVariant,
} from "./attempt-orders-codex-driver"

/**
 * Each variant's fixed count of seeded random orders, for each of its two seeds. One seed's orders
 * may add a tenth of the whole cover's time. Each variant's last line prints the milliseconds its
 * cover orders and its seeded orders took, so a reader can compare them with that bound; nothing
 * enforces it (the attempt-order section of `.github/ci-notes/ci-job-pi-shared.md` gives the readings).
 */
const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 450, command: 60 }

// Bun's guard fails the row but does not stop its body. So teardown stops the body before its next
// order, and waits for the order it is running before the attempt owner's records, which are this
// process's, are reset and `temporaryDirectory`'s `afterAll` removes that order's directory.
let rowEnded = false
let running: { readonly held: ShardOrder; readonly order: Promise<void> } | undefined
afterEach(async () => {
  rowEnded = true
  const active = running
  try {
    if (active !== undefined) {
      console.error(
        `The row ended while its body ran ${formatShardOrder(active.held)}\nIts teardown waits for that order to end before it resets the attempt owner's records`,
      )
      try {
        await active.order
      } catch (error) {
        console.error("That order drained with an error")
        throw error
      }
      console.error("That order drained normally")
    }
  } finally {
    resetUserTurnAcceptsForTests()
  }
})

const shard = orderShard()
const seed = orderSeed()
const draw = orderDraw()
const directory = join(temporaryDirectory("codex-attempt-transitions-"), "order")

/** Runs one order of the shard in `directory`, made for it and removed after it. */
async function runShardOrder(variant: CodexOrderVariant, held: ShardOrder): Promise<void> {
  let driver: CodexOrderDriver | undefined
  mkdirSync(directory)
  try {
    driver = await CodexOrderDriver.start(variant, directory)
    await runOrder(held.order, driver)
  } catch (error) {
    throw new Error(
      `${formatShardOrder(held)}\n${messageFor(error)}\nDispatch received ${driver?.posted() ?? "no driver started"}`,
      { cause: error },
    )
  } finally {
    rmSync(directory, { recursive: true, force: true })
  }
}

test("Codex attempt-order transition-cover eighth and seeded orders", async () => {
  for (const variant of CODEX_ORDER_VARIANTS) {
    const plan = shardPlan(ordersFor(variant.host, variant.kind, variant.mode), shard, draw, {
      seed,
      count: RANDOM_ORDERS[variant.kind],
    })
    console.log(plan.summary)
    const spent = { cover: { orders: 0, ms: 0 }, seeded: { orders: 0, ms: 0 } }
    for (const held of plan.orders) {
      const started = performance.now()
      const order = runShardOrder(variant, held)
      running = { held, order }
      try {
        await order
      } finally {
        running = undefined
      }
      // The body waits only here, so only here can Bun's guard have ended the row, failing it.
      if (rowEnded) {
        console.error("The row has ended, so its body starts no further order")
        return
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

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
  shardVariants,
} from "@legion/pi-shared/test/attempt-order-shards"
import { type AttemptKind, ordersFor, runOrder } from "@legion/pi-shared/test/attempt-orders"
import { memoryRoot } from "@legion/test-fixtures/memory-root"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import {
  CLAUDE_ORDER_VARIANTS,
  ClaudeOrderDriver,
  type ClaudeOrderVariant,
} from "./attempt-orders-claude-driver"

const RANDOM_ORDERS: Readonly<
  Record<(typeof CLAUDE_ORDER_VARIANTS)[number]["mode"], Readonly<Record<AttemptKind, number>>>
> = {
  bridge: { plain: 1100, command: 1100 },
  "mod-prompt": { plain: 1900, command: 1100 },
}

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
const directory = join(
  temporaryDirectory("claude-attempt-transitions-", { root: memoryRoot() }),
  "order",
)

async function runShardOrder(variant: ClaudeOrderVariant, held: ShardOrder): Promise<void> {
  mkdirSync(directory)
  try {
    await runOrder(held.order, await ClaudeOrderDriver.start(variant, directory))
  } catch (error) {
    throw new Error(`${formatShardOrder(held)}\n${messageFor(error)}`, {
      cause: error,
    })
  } finally {
    rmSync(directory, { recursive: true, force: true })
  }
}

test("Claude Code attempt-order transition-cover eighth and seeded orders", async () => {
  for (const variant of shardVariants(CLAUDE_ORDER_VARIANTS, shard)) {
    const plan = shardPlan(ordersFor("claude", variant.kind, variant.mode), shard, draw, {
      seed,
      count: RANDOM_ORDERS[variant.mode][variant.kind],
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
      if (rowEnded) {
        console.error("The row has ended, so its body starts no further order")
        return
      }
      const tally = held.selection.selection === "random" ? spent.seeded : spent.cover
      tally.orders++
      tally.ms += performance.now() - started
    }
    console.log(
      `Completed ${plan.orders.length} orders for claude/${variant.kind}/${variant.mode}: ${spent.cover.orders} transition-cover orders in ${Math.round(spent.cover.ms)} ms, ${spent.seeded.orders} seeded orders in ${Math.round(spent.seeded.ms)} ms`,
    )
  }
})

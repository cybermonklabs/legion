/**
 * The shared attempt-order cell cover (`cellCover`, `@legion/pi-shared/test/attempt-orders`) on
 * Claude Code's real router, turn-state file, channel queue, mod session and Stop, for each of
 * its four variants (`./attempt-orders-claude-driver`). Each order of a cover is a row: a row
 * fails at the first step where what reached Dispatch, the native host or the outcome differs
 * from the shared table, and names the order and the call that replays it.
 */
import { afterEach, describe, test } from "bun:test"
import { messageFor } from "@legion/envoy-client/errors"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import {
  cellCover,
  formatSelectedOrder,
  ordersFor,
  runOrder,
  selectionSummary,
} from "@legion/pi-shared/test/attempt-orders"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { CLAUDE_ORDER_VARIANTS, ClaudeOrderDriver } from "./attempt-orders-claude-driver"

// The attempt owner's records are this process's, and `bun test` runs every row in one process.
afterEach(resetUserTurnAcceptsForTests)

const stateDirectories = temporaryDirectories("claude-attempt-orders-")

describe("Claude Code attempt-order cell cover", () => {
  for (const variant of CLAUDE_ORDER_VARIANTS) {
    const generated = ordersFor("claude", variant.kind, variant.mode)
    const selection = cellCover(generated)
    for (const [index, order] of selection.orders.entries()) {
      test(`claude/${variant.kind}/${variant.mode} order ${index} of ${selection.orders.length}`, async () => {
        if (index === 0) console.log(selectionSummary(generated, selection))
        try {
          await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
        } catch (error) {
          throw new Error(`${formatSelectedOrder(selection, index)}\n${messageFor(error)}`, {
            cause: error,
          })
        }
      })
    }
  }
})

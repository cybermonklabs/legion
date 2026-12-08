/**
 * The shared attempt-order cell cover (`cellCover`, `@legion/pi-shared/test/attempt-orders`) on
 * Codex's real router, turn-state file, channel queue, Codex delivery, live view and native
 * admission store, for each of its two variants (`./attempt-orders-codex-driver`). Each order of
 * a cover is a row: a row fails at the first step where what reached Dispatch, the native host or
 * the outcome differs from the shared table, and names the order, the call that replays it and
 * every request Dispatch received.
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
import { CODEX_ORDER_VARIANTS, CodexOrderDriver } from "./attempt-orders-codex-driver"

// The attempt owner's records are this process's, and `bun test` runs every row in one process.
afterEach(resetUserTurnAcceptsForTests)

const stateDirectories = temporaryDirectories("codex-attempt-orders-")

describe("Codex attempt-order cell cover", () => {
  for (const variant of CODEX_ORDER_VARIANTS) {
    const generated = ordersFor(variant.host, variant.kind, variant.mode)
    const selection = cellCover(generated)
    for (const [index, order] of selection.orders.entries()) {
      test(`codex/${variant.kind}/${variant.mode} order ${index} of ${selection.orders.length}`, async () => {
        if (index === 0) console.log(selectionSummary(generated, selection))
        const driver = await CodexOrderDriver.start(variant, stateDirectories())
        try {
          await runOrder(order, driver)
        } catch (error) {
          throw new Error(
            `${formatSelectedOrder(selection, index)}\n${messageFor(error)}\nDispatch received ${driver.posted()}`,
            { cause: error },
          )
        }
      })
    }
  }
})

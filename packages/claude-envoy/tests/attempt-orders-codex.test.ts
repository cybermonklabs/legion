/**
 * The shared attempt-order cell cover (`cellCover`, `@legion/pi-shared/test/attempt-orders`) on
 * Codex's real router, turn-state file, channel queue, Codex delivery, live view and native
 * admission store, for each of its two variants (`./attempt-orders-codex-driver`), and named
 * orders outside that cover, each a regression of its own. Each order is a row, which fails at
 * the first step where what reached Dispatch, the native host or the outcome differs from the
 * shared table, and names the order and every request Dispatch received; a cover's row names the
 * call that replays its order too.
 */
import { afterEach, describe, test } from "bun:test"
import { messageFor } from "@legion/envoy-client/errors"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import {
  type AttemptOrder,
  advanceOrderState,
  formatOrderStep,
  initialOrderState,
  nextOrderSteps,
  type OrderStep,
} from "@legion/pi-shared/attempt-table"
import {
  cellCover,
  formatOrder,
  formatSelectedOrder,
  ordersFor,
  runOrder,
  selectionSummary,
} from "@legion/pi-shared/test/attempt-orders"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  CODEX_ORDER_VARIANTS,
  CodexOrderDriver,
  type CodexOrderVariant,
} from "./attempt-orders-codex-driver"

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

/** An order from its steps as `formatOrderStep` prints them; each must be a step the model offers. */
function labelled(variant: CodexOrderVariant, labels: readonly string[]): AttemptOrder {
  let state = initialOrderState()
  const order: OrderStep[] = []
  for (const label of labels) {
    const step = nextOrderSteps(state, variant).steps.find(
      (next) => formatOrderStep(next) === label,
    )
    if (step === undefined)
      throw new Error(`${label} is no allowed step after [${formatOrder(order)}]`)
    order.push(step)
    state = advanceOrderState(state, step, variant)
  }
  return order
}

const PLAIN: CodexOrderVariant = { host: "codex", kind: "plain", mode: "not-applicable" }
const COMMAND: CodexOrderVariant = { host: "codex", kind: "command", mode: "not-applicable" }

// Orders the cell cover takes none of, each a regression of its own.
describe("Codex attempt-order regressions", () => {
  for (const [variant, name, labels] of [
    [
      COMMAND,
      "the restored process's refusal of a slash Send accepted before the restart reports the command refused, and Dispatch keeps it",
      [
        "frame@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
        "restart@0.1",
        "pass@1.1",
        "reply(1/reply/1)",
      ],
    ],
    [
      PLAIN,
      "a native write while a recovery pass's queue call is held is confirmed once that pass's step ends",
      [
        "frame@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
        "restart@0.1",
        "pass@1.1",
        "recover(1/recover/1)",
        "write@1.1",
        "handoff-complete@1.1",
      ],
    ],
    [
      PLAIN,
      "a native write after the frame's handoff, while a recovery pass's /recover is open, is confirmed once that pass's step ends",
      [
        "frame@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
        "handoff-complete@0.1",
        "pass@0.1",
        "write@0.1",
      ],
    ],
    [
      COMMAND,
      "a queued frame of a confirmed command settles as taken without asking Dispatch",
      [
        "frame@0.1",
        "restart@0.1",
        "accept(0/accept/1)",
        "pass@1.1",
        "redeliver@1.1",
        "recover(1/recover/1)",
        "reply(1/reply/1)",
        "reply-answer(1/reply/1)",
      ],
    ],
    [
      COMMAND,
      "an answered command refusal confirms the reservation before the next recovery pass",
      [
        "frame@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
        "reply(0/reply/1)",
        "reply-answer(0/reply/1)",
        "pass@0.1",
      ],
    ],
  ] as const) {
    test(name, async () => {
      const order = labelled(variant, labels)
      const driver = await CodexOrderDriver.start(variant, stateDirectories())
      try {
        await runOrder(order, driver)
      } catch (error) {
        throw new Error(`${messageFor(error)}\nDispatch received ${driver.posted()}`, {
          cause: error,
        })
      }
    })
  }
})

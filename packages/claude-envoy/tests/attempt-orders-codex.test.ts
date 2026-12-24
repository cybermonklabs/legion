import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { mkdirSync, rmSync } from "node:fs"
import { join } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import {
  cellCover,
  formatSelectedOrder,
  labelledOrder,
  ordersFor,
  runOrder,
  selectionSummary,
} from "@legion/pi-shared/test/attempt-orders"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import {
  CODEX_ORDER_VARIANTS,
  CodexOrderDriver,
  type CodexOrderVariant,
} from "./attempt-orders-codex-driver"

afterEach(resetUserTurnAcceptsForTests)

const directory = join(temporaryDirectory("codex-attempt-orders-"), "order")
beforeEach(() => mkdirSync(directory))
afterEach(() => rmSync(directory, { recursive: true, force: true }))

describe("Codex attempt-order cell cover", () => {
  for (const variant of CODEX_ORDER_VARIANTS) {
    const generated = ordersFor(variant.host, variant.kind, variant.mode)
    const selection = cellCover(generated)
    for (const [index, order] of selection.orders.entries()) {
      test(`codex/${variant.kind}/${variant.mode} order ${index} of ${selection.orders.length}`, async () => {
        if (index === 0) console.log(selectionSummary(generated, selection))
        const driver = await CodexOrderDriver.start(variant, directory)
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

const PLAIN: CodexOrderVariant = { host: "codex", kind: "plain", mode: "not-applicable" }
const COMMAND: CodexOrderVariant = { host: "codex", kind: "command", mode: "not-applicable" }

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
      "a recovery pass after the frame's handoff asks Dispatch nothing, and a native write while a redelivered frame's /recover is open is confirmed once that frame's step ends",
      [
        "frame@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
        "handoff-complete@0.1",
        "pass@0.1",
        "redeliver@0.1",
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
      const order = labelledOrder(variant, labels)
      const driver = await CodexOrderDriver.start(variant, directory)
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

test("a heartbeat after a restarted process's pass queued the Send and its redelivered frame recovered it asks Dispatch nothing before the native row, which posts the one write receipt", async () => {
  const order = labelledOrder(PLAIN, [
    "frame@0.1",
    "accept(0/accept/1)",
    "restart@0.1",
    "pass@1.1",
    "recover(1/recover/1)",
    "handoff-complete@1.1",
    "redeliver@1.1",
    "recover(1/recover/2)",
    "pass@1.2",
    "write@1.1",
  ])
  const driver = await CodexOrderDriver.start(PLAIN, directory)
  try {
    await runOrder(order, driver)
  } catch (error) {
    throw new Error(`${messageFor(error)}\nDispatch received ${driver.posted()}`, {
      cause: error,
    })
  }
  expect(driver.posted()).toBe("0/accept; 1/recover; 1/recover; 1/written")
  expect(driver.nativeInputs).toEqual([driver.dispatch.body])
})

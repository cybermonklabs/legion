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
  advanceOrderState,
  type AttemptOrder,
  formatOrderStep,
  initialOrderState,
  nextOrderSteps,
  type OrderStep,
  type OrderVariant,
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
import { CLAUDE_ORDER_VARIANTS, ClaudeOrderDriver } from "./attempt-orders-claude-driver"

// The attempt owner's records are this process's, and `bun test` runs every row in one process.
afterEach(resetUserTurnAcceptsForTests)

const stateDirectories = temporaryDirectories("claude-attempt-orders-")

/** An order from its steps as `formatOrderStep` prints them; each must be a step the model offers. */
function labelled(variant: OrderVariant, labels: readonly string[]): AttemptOrder {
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

// The shortest order in which Claude Code writes a prompt's row while a frame's /recover holds
// the attempt: the mod took the first frame's prompt, and a redelivered frame recovers the attempt.
// The receipt of that native write is an action on the attempt, so none reaches Dispatch while the
// recovery holds it; the recovering frame confirms the write itself once its answer shows it
// pending, and the observer's own turn then finds it confirmed.
test("a native write Claude Code makes while a redelivered frame's recovery holds the attempt posts its receipt only through the attempt's owner", async () => {
  const variant = { kind: "plain", mode: "mod-prompt" } as const
  const order = labelled({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "handoff-complete@0.1",
    "redeliver@0.1",
    "write@0.1",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
  if (result.key !== "claude/plain/mod-prompt/none/0")
    throw new Error(`${formatOrder(order)} settled as ${result.key}`)
})

for (const variant of CLAUDE_ORDER_VARIANTS) {
  test(`a Stop before any restarted frame withdraws the restored Send (${variant.kind}/${variant.mode})`, async () => {
    const order = labelled({ host: "claude", ...variant }, [
      "frame@0.1",
      "restart@0.1",
      "stop@1.1",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
  })
}

for (const mode of ["bridge", "mod-prompt"] as const) {
  test(`a Stop leaves a duplicate queued frame of a written or mod-held Send taken (${mode})`, async () => {
    const variant = { kind: "plain", mode } as const
    const order = labelled({ host: "claude", ...variant }, [
      "frame@0.1",
      "redeliver@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      ...(mode === "bridge" ? ["write@0.1"] : []),
      "stop@0.1",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
  })

  test(`a frame of a withdrawn slash Send asks Dispatch what it holds (${mode})`, async () => {
    const variant = { kind: "command", mode } as const
    const order = labelled({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "stop@0.1",
      "redeliver@0.1",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
  })
}

test("a later frame of a Send the bridge withdrew posts no second refusal", async () => {
  const variant = { kind: "plain", mode: "bridge" } as const
  const order = labelled({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "stop@0.1",
    "restart@0.1",
    "redeliver@1.1",
  ])
  await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
})

for (const mode of ["bridge", "mod-prompt"] as const) {
  test(`a Stop leaves a restored command whose refusal is already being posted alone (${mode})`, async () => {
    const variant = { kind: "command", mode } as const
    const order = labelled({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "restart@0.1",
      "pass@1.1",
      "stop@1.1",
      "stop-answer@1.1",
      "redeliver@1.1",
      "reply(1/reply/1)",
      "reply-answer(1/reply/1)",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
  })

  test(`a withdrawn restored command's recovery pass asks Dispatch after its frame (${mode})`, async () => {
    const variant = { kind: "command", mode } as const
    const order = labelled({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "restart@0.1",
      "stop@1.1",
      "redeliver@1.1",
      "pass@1.1",
      "recover(1/recover/1)",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
  })
}

describe("Claude Code saved attempt outcomes", () => {
  for (const [kind, mode, name, labels] of [
    [
      "plain",
      "bridge",
      "a frame of a confirmed Send settles as taken without asking Dispatch",
      [
        "frame@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
        "write@0.1",
        "reply(0/written/1)",
        "reply-answer(0/written/1)",
        "redeliver@0.1",
      ],
    ],
    [
      "plain",
      "bridge",
      "a frame saves its settled accept answer before a queued recovery pass takes the owner",
      [
        "frame@0.1",
        "pass@0.1",
        "stop@0.1",
        "stop-answer@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
      ],
    ],
    [
      "command",
      "bridge",
      "an answered command reply stays answered after restart and is not posted twice",
      [
        "frame@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
        "command-start@0.1",
        "command-result@0.1",
        "reply(0/reply/1)",
        "reply-answer(0/reply/1)",
        "restart@0.1",
        "pass@1.1",
      ],
    ],
  ] as const) {
    test(name, async () => {
      const variant = { kind, mode }
      const order = labelled({ host: "claude", ...variant }, labels)
      await runOrder(order, await ClaudeOrderDriver.start(variant, stateDirectories()))
    })
  }
})

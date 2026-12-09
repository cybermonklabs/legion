/**
 * The shared attempt-order cell cover (`cellCover`, `@legion/pi-shared/test/attempt-orders`) on
 * Claude Code's real router, turn-state file, channel queue, mod session and Stop, for each of
 * its four variants (`./attempt-orders-claude-driver`). Each order of a cover is a row: a row
 * fails at the first step where what reached Dispatch, the native host or the outcome differs
 * from the shared table, and names the order and the call that replays it.
 */
import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { mkdirSync, rmSync } from "node:fs"
import { join } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import {
  ATTEMPT_FRAME_BODY,
  cellCover,
  formatOrder,
  formatSelectedOrder,
  labelledOrder,
  ordersFor,
  runOrder,
  selectionSummary,
} from "@legion/pi-shared/test/attempt-orders"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { CLAUDE_ORDER_VARIANTS, ClaudeOrderDriver } from "./attempt-orders-claude-driver"

// The attempt owner's records are this process's, and `bun test` runs every row in one process.
afterEach(resetUserTurnAcceptsForTests)

const directory = join(temporaryDirectory("claude-attempt-orders-"), "order")
beforeEach(() => mkdirSync(directory))
afterEach(() => rmSync(directory, { recursive: true, force: true }))

describe("Claude Code attempt-order cell cover", () => {
  for (const variant of CLAUDE_ORDER_VARIANTS) {
    const generated = ordersFor("claude", variant.kind, variant.mode)
    const selection = cellCover(generated)
    for (const [index, order] of selection.orders.entries()) {
      test(`claude/${variant.kind}/${variant.mode} order ${index} of ${selection.orders.length}`, async () => {
        if (index === 0) console.log(selectionSummary(generated, selection))
        try {
          await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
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
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "handoff-complete@0.1",
    "redeliver@0.1",
    "write@0.1",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  if (result.key !== "claude/plain/mod-prompt/none/0")
    throw new Error(`${formatOrder(order)} settled as ${result.key}`)
})

for (const variant of CLAUDE_ORDER_VARIANTS) {
  test(`a Stop before any restarted frame withdraws the restored Send (${variant.kind}/${variant.mode})`, async () => {
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "restart@0.1",
      "stop@1.1",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  })
}

test("a bridge write whose save death interrupts is restored before a Stop and confirmed by recovery", async () => {
  const variant = { kind: "plain", mode: "bridge" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "unsaved-write@0.1",
    "stop@1.1",
    "stop-answer@1.1",
    "pass@1.1",
    "recover(1/recover/1)",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  expect(result.observed).toMatchObject({
    written: 1,
    replyPosts: 0,
    dispatch: { writeReceipt: "written", stored: "none" },
  })
})

for (const mode of ["bridge", "mod-prompt"] as const) {
  test(`a Stop leaves a duplicate queued frame of a written or mod-held Send taken (${mode})`, async () => {
    const variant = { kind: "plain", mode } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "redeliver@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      ...(mode === "bridge" ? ["write@0.1"] : []),
      "stop@0.1",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  })

  test(`a frame of a withdrawn slash Send asks Dispatch what it holds (${mode})`, async () => {
    const variant = { kind: "command", mode } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "stop@0.1",
      "redeliver@0.1",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  })
}

test("a later frame of a Send the bridge withdrew posts no second refusal", async () => {
  const variant = { kind: "plain", mode: "bridge" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "stop@0.1",
    "restart@0.1",
    "redeliver@1.1",
  ])
  await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
})

for (const mode of ["bridge", "mod-prompt"] as const) {
  test(`a Stop leaves a restored command whose refusal is already being posted alone (${mode})`, async () => {
    const variant = { kind: "command", mode } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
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
    await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  })

  test(`a withdrawn restored command's recovery pass asks Dispatch after its frame (${mode})`, async () => {
    const variant = { kind: "command", mode } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "restart@0.1",
      "stop@1.1",
      "redeliver@1.1",
      "pass@1.1",
      "recover(1/recover/1)",
    ])
    await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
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
      const order = labelledOrder({ host: "claude", ...variant }, labels)
      await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    })
  }
})

for (const variant of CLAUDE_ORDER_VARIANTS) {
  test(`the oracle rejects a forwarded stale Claude ${variant.kind}/${variant.mode} body`, async () => {
    const driver = await ClaudeOrderDriver.start(variant, directory)
    driver.dispatch.acceptedBody = ATTEMPT_FRAME_BODY[variant.kind]
    await expect(
      runOrder([{ event: "frame", generation: 0, occurrence: 1 }], driver),
    ).rejects.toThrow("native host input")
  })
}

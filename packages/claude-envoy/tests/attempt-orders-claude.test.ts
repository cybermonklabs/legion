/**
 * The shared attempt-order cell cover (`cellCover`, `@legion/pi-shared/test/attempt-orders`) on
 * Claude Code's real router, turn-state file, channel queue, mod session and Stop, for each of
 * its four variants (`./attempt-orders-claude-driver`). Each order of a cover is a row: a row
 * fails at the first step where what reached Dispatch, the native host or the outcome differs
 * from the shared table, and names the order and the call that replays it.
 */
import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { mkdirSync, readFileSync, rmSync } from "node:fs"
import { join } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import {
  ATTEMPT_MESSAGE_ID,
  ATTEMPT_SESSION_ID,
  cellCover,
  formatOrder,
  formatSelectedOrder,
  labelledOrder,
  ordersFor,
  runOrder,
  selectionSummary,
} from "@legion/pi-shared/test/attempt-orders"
import { expectedOutcome } from "@legion/pi-shared/test/attempt-table"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import {
  bridgeWithdrewReply,
  NATIVE_WRITE_UNKNOWN_REPLY,
  STOP_WITHDREW_SEND,
} from "../src/user-turn-router"
import { readUserTurnState, userTurnStateFile } from "../src/user-turn-state"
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

// Attempt 1 is withdrawn and the retry takes the turn; the mod's row of the retry is held when the
// process dies, so a pass of the restarted process answers the retry cannot-tell. The agent's
// reply then lands on the retry: Dispatch keeps only the reason of the cannot-tell reply, so it
// stores the agent's reply over it, and the retry settles answered with its write untold, after
// two reply posts.
test("an agent's reply after a pass answered the retry cannot-tell is stored over that reply", async () => {
  const variant = { kind: "plain", mode: "mod-prompt" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "redeliver@0.1",
    "pass@0.1",
    "stop@0.1",
    "stop-answer@0.1",
    "retry@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "write@0.1",
    "restart@0.1",
    "redeliver@1.1",
    "pass@1.1",
    "pass@1.2",
    "agent-reply@1.1",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  if (result.key !== "claude/plain/mod-prompt/retry/withdrawn-false/answered-true-cannot-tell/0/2")
    throw new Error(`${formatOrder(order)} settled as ${result.key}`)
})

// Beside the mod, a Send handed over before a restart that the mod never answered may still be
// written by the mod, which writes an Envoy event once. Within the Send's bound, the broker's
// redelivery of the frame that handed it over keeps that frame's event id, so the restarted
// process hands the Send over again, and the mod's record of the event keeps it from running
// twice: one write and one receipt. Control: a broker redelivery under a new event id, which hands
// nothing over.
test("beside the mod, the broker's redelivery of the frame that handed a Send over before a restart within its bound, which the mod never answered, hands it over again", async () => {
  const variant = { kind: "plain", mode: "mod-prompt" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "restart-within-bound@0.1",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  expect(result.observed).toMatchObject({
    written: 1,
    replyPosts: 0,
    dispatch: { writeReceipt: "written", stored: "none" },
  })
})

// The same Send, and in a pane a Send the bridge held untaken, with the restart past the Send's
// bound: the plugin reads the write the restart cut short as unknown, and past the bound no frame
// hands the Send over again, the broker's redelivery of its frame included: a pass posts its
// cannot-tell reply. Control: a reference that hands such a Send over again past its bound.
for (const mode of ["mod-prompt", "bridge"] as const) {
  test(`a Send handed over before a restart past its bound, which its host never answered, gets the cannot-tell reply and is handed over no second time (${mode})`, async () => {
    const variant = { kind: "plain", mode } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "restart@0.1",
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject({
      written: 0,
      replyPosts: 1,
      dispatch: { writeReceipt: "none" },
    })
  })
}

// The same Send beside the mod, of which a new delivery comes after the restart past its bound,
// under an Envoy event id of its own: the mod would write it as an event it never saw, so its frame
// hands nothing over and posts the cannot-tell reply at its recovery's answer, where a frame under
// the event id it saved would wait for a pass. Control: a reference whose new delivery waits for a
// pass as that frame does.
test("beside the mod, a new delivery of a Send handed over before a restart, which the mod never answered, gets the cannot-tell reply and is handed over no second time", async () => {
  const variant = { kind: "plain", mode: "mod-prompt" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "restart@0.1",
    "redeliver@1.1",
    "recover(1/recover/1)",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  expect(result.observed).toMatchObject({ written: 0, replyPosts: 1 })
})

// The same Send beside the mod, of which a frame with no Envoy event id comes after a plugin-only
// restart, within the bound or past it: that frame cannot say it is the one the mod's write-once
// record covers, and the mod writes a frame with none unguarded, so it hands nothing over, and the
// Send gets the cannot-tell reply at its bound, or at that frame's recovery once the bound has
// passed. Control: a frame with no event id read as the one that handed the Send over.
for (const [name, labels] of [
  ["within its bound", ["restart-within-bound@0.1", "redeliver-unnamed@1.1", "clock@1.1"]],
  ["past its bound", ["restart@0.1", "redeliver-unnamed@1.1", "recover(1/recover/1)"]],
] as const) {
  test(`beside the mod, a frame with no event id of a Send handed over before a restart ${name}, which the mod never answered, hands it over no second time, and it gets the cannot-tell reply`, async () => {
    const variant = { kind: "plain", mode: "mod-prompt" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      ...labels,
    ])
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const result = await runOrder(order, driver)
    expect(result.observed).toMatchObject({
      written: 0,
      replyPosts: 1,
      dispatch: { writeReceipt: "none", stored: "stop-error" },
    })
    expect(
      driver.dispatch.posts
        .filter((post) => post.route === "reply")
        .map(({ body: { reason } }) => reason),
    ).toEqual(["transcript_unread"])
    expect(driver.nativeInputs).toHaveLength(1)
  })
}

// The same Send beside the mod, and a Stop after a restart within its bound before any frame
// decides it: the mod may have written it, so the Stop withdraws nothing and names nothing, and
// leaves it unknown. A frame of it then asks nothing, and once the bound has passed, the first pass
// that starts after it posts the cannot-tell reply: the reply waits for the wait for a row of the
// Send's words, which a pass ends as it starts. Each order stops it at another point: before any
// frame, with a pass after the bound, and while a pass that began before the Stop still asks
// Dispatch, whose answer posts nothing. Control: a reference whose Stop withdraws such a Send.
for (const [name, labels] of [
  ["before any frame of it", ["stop@1.1", "stop-answer@1.1", "clock@1.1"]],
  [
    "and a pass then posts its reply",
    [
      "stop@1.1",
      "stop-answer@1.1",
      "clock@1.1",
      "pass@1.1",
      "recover(1/recover/1)",
      "reply(1/reply/1)",
    ],
  ],
  [
    "while a pass that began before it asks Dispatch",
    [
      "pass@1.1",
      "stop@1.1",
      "recover(1/recover/1)",
      "stop-answer@1.1",
      "clock@1.1",
      "pass@1.2",
      "recover(1/recover/2)",
      "reply(1/reply/1)",
    ],
  ],
] as const) {
  test(`beside the mod, a Stop after a restart within the bound leaves a Send handed over before it, which the mod never answered, unknown, and it gets the cannot-tell reply: ${name}`, async () => {
    const variant = { kind: "plain", mode: "mod-prompt" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "restart-within-bound@0.1",
      ...labels,
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject({ written: 0, replyPosts: 1 })
  })
}

// In a pane, a Send the bridge holds untaken when the process restarts within its bound may still
// be taken: the bridge keeps its line under the attempt's own id. A Stop before any frame decides
// it withdraws and names nothing, and leaves it unknown, resting on that line's own row. A frame of
// it then asks nothing, and once the bound has passed a pass posts its cannot-tell reply, a pass
// that began before the Stop too, since no wait for a row of its words holds it. The row never
// comes, so the transcript's row sync finds nothing to supersede the reply with. Controls: a
// reference whose Stop withdraws such a Send, and a driver whose turn state syncs no row, which
// takes the unread row as written.
for (const [name, labels] of [
  ["before any frame of it", ["stop@1.1", "stop-answer@1.1", "clock@1.1"]],
  [
    "while a pass that began before it asks Dispatch",
    [
      "pass@1.1",
      "stop@1.1",
      "clock@1.1",
      "recover(1/recover/1)",
      "reply(1/reply/1)",
      "stop-answer@1.1",
    ],
  ],
] as const) {
  test(`in a pane, a Stop after a restart within the bound leaves a Send the bridge held untaken before it unknown, and it gets the cannot-tell reply: ${name}`, async () => {
    const variant = { kind: "plain", mode: "bridge" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "restart-within-bound@0.1",
      ...labels,
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject({
      written: 0,
      replyPosts: 1,
      dispatch: { writeReceipt: "none" },
    })
  })
}

// A write that ends unanswered may have run: the host may still hold the Send. Within the Send's
// bound a frame may hand it over again: in a pane any frame, since the bridge keeps the line under
// the attempt's own id, so the redelivery hands it over and that write ends unanswered too; beside
// the mod only one under the event id that handed it over, so a new delivery asks nothing. Once the
// bound has passed nothing hands it over again, and the Send gets the cannot-tell reply at the next
// pass. Controls: a plugin whose bound never passes (no `pastBoundAfterUnseenWrite`), and one whose
// mod write-once record covers a frame under any event id.
for (const [mode, labels] of [
  [
    "bridge",
    [
      "write-unanswered@0.1",
      "redeliver@0.1",
      "recover(0/recover/1)",
      "write-unanswered@0.2",
      "clock@0.1",
    ],
  ],
  ["mod-prompt", ["write-unanswered@0.1", "redeliver@0.1", "clock@0.1"]],
] as const) {
  test(`a Send whose write ended unanswered is handed over again only within its bound, and then gets the cannot-tell reply (${mode})`, async () => {
    const variant = { kind: "plain", mode } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      ...labels,
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject({
      written: 0,
      replyPosts: 1,
      dispatch: { writeReceipt: "none" },
    })
  })
}

// A Stop after a restart withdraws a restored reservation no frame has answered by its record, and
// that record's save fails: the withdrawal stays in memory while the save goes again, so the frame
// that comes back reads it and hands nothing over, and the Stop names the Send once a save lands.
// Control: a save that fails takes the withdrawal back (`UserTurnState.withdraw`).
for (const mode of ["bridge", "mod-prompt"] as const) {
  test(`a Stop whose save fails keeps the withdrawal of a restored Send, which its returning frame reads, and names it once a save lands (${mode})`, async () => {
    const variant = { kind: "plain", mode } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "restart@0.1",
      "stop-save-fails@1.1",
      "redeliver@1.1",
      "recover(1/recover/1)",
      "saves-land@1.1",
      "stop-answer@1.1",
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject({
      written: 0,
      replyPosts: 0,
      dispatch: { stored: "withdrawn" },
    })
  })
}

// Beside the mod, a Stop covers a prompt the mod still writes, and that cover's save fails: the
// Stop answers only once a save lands, naming nothing. A restart then leaves the Send unknown, a
// redelivery hands nothing over, and the cannot-tell reply posts once the bound has passed.
// Control: a Stop that answers while its cover is unsaved.
test("beside the mod, a Stop whose save fails covers a prompt in flight, answers once a save lands, and after a restart the Send gets the cannot-tell reply at its bound", async () => {
  const variant = { kind: "plain", mode: "mod-prompt" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "stop-save-fails@0.1",
    "saves-land@0.1",
    "stop-answer@0.1",
    "restart-within-bound@0.1",
    "redeliver@1.1",
    "clock@1.1",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  expect(result.observed).toMatchObject({
    written: 0,
    replyPosts: 1,
    dispatch: { writeReceipt: "none" },
  })
})

// In a pane, a restart whose read of the transcript fails leaves each restored Send's write unread.
// A frame of a restored reservation then hands nothing over and asks nothing, since the Send's own
// row could decide it, until a recovery pass reads the transcript again, finds no row, and its
// frame then hands the Send over. Control: a frame that does not wait for that read.
test("in a pane, a frame of a restored Send before the restore's failed read is made again hands nothing over and asks nothing", async () => {
  const variant = { kind: "plain", mode: "bridge" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "restart-read-fails@0.1",
    "redeliver@1.1",
    "pass@1.1",
    "recover(1/recover/1)",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  expect(result.observed).toMatchObject({
    written: 1,
    replyPosts: 0,
    dispatch: { writeReceipt: "written" },
  })
})

// The same failed read, and a Stop before any frame. A reservation never handed over, whose record
// shows no write that may have run, is withdrawn by its record and named at once: no host holds a
// Send never written, so no read can find its row. Its frame then refuses, and nothing is written.
// A Send handed over before the restart is left unknown: its host may hold it, so the Stop withdraws
// nothing, a redelivery hands nothing over, and the cannot-tell reply posts once the bound has
// passed. Controls: a Stop that withdraws nothing by record while the read is pending, and one
// that leaves a handed Send alone while it is.
for (const [name, handed, labels, observed] of [
  [
    "withdraws a reservation never handed over by its record, and names it at once",
    [],
    ["stop-answer@1.1", "write@1.1"],
    { written: 0, replyPosts: 0, dispatch: { stored: "withdrawn" } },
  ],
  [
    "leaves a Send handed over before it unknown, and it gets the cannot-tell reply at its bound",
    ["answer(0/accept/1)"],
    ["stop-answer@1.1", "clock@1.1"],
    { written: 0, replyPosts: 1, dispatch: { writeReceipt: "none" } },
  ],
] as const) {
  test(`in a pane, a Stop while the restore's read of the transcript is pending ${name}`, async () => {
    const variant = { kind: "plain", mode: "bridge" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      ...handed,
      "restart-read-fails@0.1",
      "stop@1.1",
      "pass@1.1",
      "recover(1/recover/1)",
      "redeliver@1.1",
      ...labels,
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject(observed)
  })
}

// In a pane, a Stop whose cancel cannot reach the Send's line, on its way to the bridge or being
// taken by Claude Code, withdraws and names nothing of it, and covers it: the line's answer decides
// it. Where Claude Code takes the line, the Send is written and gets its receipt. Where its save
// fails, the Stop answers once a save lands; a restart then cuts the line short, which leaves the
// Send unknown, so a redelivery hands nothing over and the cannot-tell reply posts once the bound
// has passed. Controls: a Stop that leaves such a Send uncovered, and a restart that drops its
// cover.
for (const [name, labels, observed] of [
  [
    "and Claude Code takes the line: the Send is written",
    ["stop@0.1", "stop-answer@0.1", "write@0.1", "reply(0/written/1)"],
    { written: 1, replyPosts: 0, dispatch: { writeReceipt: "written", stored: "none" } },
  ],
  [
    "and a restart cuts the line short after the Stop's save lands: the Send gets the cannot-tell reply at its bound",
    [
      "stop-save-fails@0.1",
      "saves-land@0.1",
      "stop-answer@0.1",
      "restart-within-bound@0.1",
      "redeliver@1.1",
      "clock@1.1",
    ],
    { written: 0, replyPosts: 1, dispatch: { writeReceipt: "none" } },
  ],
] as const) {
  test(`in a pane, a Stop whose cancel cannot reach the Send's line covers it, ${name}`, async () => {
    const variant = { kind: "plain", mode: "bridge" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "line-unreached@0.1",
      ...labels,
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject(observed)
  })
}

// In a pane, a write whose connection ended unanswered leaves the Send unknown, and the bridge
// keeps its line queued. A Stop whose cancel cannot reach that line leaves the Send unknown and
// names nothing; a second Stop's cancel then reaches the line and removes it untaken, which
// withdraws the Send, and the second Stop's answer names it Not run. Its bound passing between the
// two Stops changes nothing while no pass has asked for its cannot-tell reply. Control: a Send a
// Stop left unknown, which the bridge's removal does not withdraw.
for (const [name, labels] of [
  ["", []],
  [" after its bound, before any pass", ["clock@0.1"]],
] as const) {
  test(`in a pane, a second Stop whose cancel reaches the line of a Send the first one left unknown withdraws it${name}, and names it`, async () => {
    const variant = { kind: "plain", mode: "bridge" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "line-unreached@0.1",
      "write-unanswered@0.1",
      "stop@0.1",
      "stop-answer@0.1",
      ...labels,
      "stop@0.2",
      "stop-answer@0.1",
    ])
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const result = await runOrder(order, driver)
    expect(result.observed).toMatchObject({
      sees: "not-run",
      written: 0,
      replyPosts: 0,
      dispatch: { writeReceipt: "none", stored: "withdrawn" },
    })
    expect(
      driver.dispatch.posts
        .filter((post) => post.route === "stop-answer")
        .map(({ body: { withdrawn_attempts: named } }) => named),
    ).toEqual([[], [1]])
  })
}

// The same Send, whose cannot-tell reply a pass posts once its bound has passed, before the second
// Stop: that reply answers it, and Dispatch would record the Stop's naming over it, so the second
// Stop names nothing, and the bridge's removal of the line posts its late withdrawal reply, with
// the Stop's turn, over the cannot-tell reply. The same holds while that reply is on its way:
// Dispatch may already hold it, so the Stop names nothing, and the late reply follows once the
// post's answer comes back. Controls: a Stop that names such a Send while its reply is on its way,
// and a removal that finds no mark to answer late.
for (const [name, labels] of [
  [
    "has posted",
    ["recover(0/recover/1)", "reply(0/reply/1)", "reply-answer(0/reply/1)", "stop@0.2"],
  ],
  ["is on its way to Dispatch", ["recover(0/recover/1)", "stop@0.2"]],
  [
    "is stored and Dispatch's answer to it is on its way",
    ["recover(0/recover/1)", "reply(0/reply/1)", "stop@0.2"],
  ],
] as const) {
  test(`in a pane, a second Stop whose cancel removes the line of a Send left unknown whose cannot-tell reply ${name} names nothing, and the bridge's withdrawal reply follows`, async () => {
    const variant = { kind: "plain", mode: "bridge" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "line-unreached@0.1",
      "write-unanswered@0.1",
      "stop@0.1",
      "stop-answer@0.1",
      "clock@0.1",
      "pass@0.1",
      ...labels,
      "stop-answer@0.1",
    ])
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const result = await runOrder(order, driver)
    expect(result.observed).toMatchObject({
      sees: "stop-failed",
      written: 0,
      replyPosts: 2,
      dispatch: { writeReceipt: "none", stored: "stop-error" },
    })
    expect(
      driver.dispatch.posts
        .filter((post) => post.route === "stop-answer")
        .map(({ body: { withdrawn_attempts: named } }) => named),
    ).toEqual([[], []])
    expect(
      driver.dispatch.posts
        .filter((post) => post.route === "reply")
        .map(({ body: { error } }) => error),
    ).toEqual([
      NATIVE_WRITE_UNKNOWN_REPLY,
      bridgeWithdrewReply("withdrawn by a stop of turn turn-running"),
    ])
  })
}

// A frame hands a Send over only once its save of the handed record lands, and no host has the
// Send before then, so a Stop while that save is held withdraws it by its record and names it. The
// frame reads the record again once the save lands, finds the withdrawal, and writes nothing; with
// no Stop, it hands the Send over then, which is written once. Control: a frame that does not
// read the record again after its handed save.
for (const mode of ["bridge", "mod-prompt"] as const) {
  for (const [name, labels, observed, inputs] of [
    [
      "a Stop while the save is held withdraws the Send, which the frame then writes nothing of",
      ["stop@0.1", "handed-save-lands@0.1", "stop-answer@0.1"],
      { sees: "not-run", written: 0, dispatch: { stored: "withdrawn" } },
      0,
    ],
    [
      "with no Stop the frame hands the Send over once the save lands",
      ["handed-save-lands@0.1", "write@0.1"],
      { written: 1, dispatch: { writeReceipt: "written" } },
      1,
    ],
  ] as const) {
    test(`a hand-over whose save of the handed record the disk holds: ${name} (${mode})`, async () => {
      const variant = { kind: "plain", mode } as const
      const order = labelledOrder({ host: "claude", ...variant }, [
        "frame@0.1",
        "accept(0/accept/1)",
        "handed-save-held@0.1",
        "answer(0/accept/1)",
        ...labels,
      ])
      const driver = await ClaudeOrderDriver.start(variant, directory)
      const result = await runOrder(order, driver)
      expect(result.observed).toMatchObject(observed)
      expect(driver.nativeInputs).toHaveLength(inputs)
    })
  }
}

// Beside the mod, a Send handed over with its handoff record written whose write request never
// reaches the mod was written by nothing, so the plugin clears that record before it saves the
// refusal, and the next frame records the hand-over again and hands the Send over, which the mod
// writes once. Control: a refusal that clears no record, which stays.
test("beside the mod, a write request that is not sent clears the Send's handoff record, and the next offer records it again and is written once", async () => {
  const variant = { kind: "plain", mode: "mod-prompt" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "request-not-sent@0.1",
    "redeliver@0.1",
    "recover(0/recover/1)",
    "write@0.1",
    "handoff-complete@0.1",
    "reply(0/written/1)",
  ])
  const driver = await ClaudeOrderDriver.start(variant, directory)
  const result = await runOrder(order, driver)
  expect(result.observed).toMatchObject({
    written: 1,
    replyPosts: 0,
    dispatch: { writeReceipt: "written" },
  })
  expect(driver.dispatch.handoffs).toEqual(["record 1", "clear 1", "record 1"])
})

// Beside the mod, a Send handed over before a restart within its bound, which the mod never
// answered, is handed over again by the broker's redelivery of that frame, and the mod, unbound
// after the plugin's restart, never gets that second write request. That says only that the second
// offer wrote nothing; the first may have, so the record stays handed with its write unknown, no
// refusal reply posts, its handoff record is not cleared, nothing writes the Send again, and the
// cannot-tell reply posts once the bound has passed. With a Stop that covers the second offer
// before that refusal, the Stop names nothing and the same holds. Control: a refusal read by what
// its own answer says alone, which takes the hand-over back and clears the record.
for (const [name, labels] of [
  ["", ["request-not-sent@1.1"]],
  [" under a Stop's cover", ["stop@1.1", "request-not-sent@1.1", "stop-answer@1.1"]],
] as const) {
  test(`beside the mod, a second offer the mod never got after a restart${name} keeps the Send handed with its write unknown, and it gets the cannot-tell reply at its bound`, async () => {
    const variant = { kind: "plain", mode: "mod-prompt" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "restart-within-bound@0.1",
      "broker-redeliver@1.1",
      "recover(1/recover/1)",
      ...labels,
      "clock@1.1",
    ])
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const result = await runOrder(order, driver)
    expect(result.observed).toMatchObject({
      written: 0,
      replyPosts: 1,
      dispatch: { writeReceipt: "none" },
    })
    expect(driver.dispatch.handoffs).toEqual(["record 1", "record 1"])
  })
}

// Beside the mod, a refusal that wrote nothing of a Send a Stop covers comes after the Stop's
// answer, which names nothing of it: the Send settles failed once with the refusal's text, and a
// redelivered frame hands it over no more. The same holds where the refusal comes after Dispatch
// answered the Stop. Control: a refusal of a covered Send that uncovers and unhands it.
for (const [name, labels] of [
  ["before Dispatch answers the Stop", ["request-not-sent@0.1", "stop-answer@0.1"]],
  ["after Dispatch answers the Stop", ["stop-answer@0.1", "request-not-sent@0.1"]],
] as const) {
  test(`beside the mod, a refusal that wrote nothing of a Send a Stop covers, ${name}, settles it failed once and hands it over no more`, async () => {
    const variant = { kind: "plain", mode: "mod-prompt" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "stop@0.1",
      ...labels,
      "redeliver@0.1",
    ])
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const result = await runOrder(order, driver)
    expect(result.observed).toMatchObject({
      sees: "stop-failed",
      written: 0,
      replyPosts: 1,
      dispatch: { writeReceipt: "none", stored: "stop-error" },
    })
    expect(driver.dispatch.handoffs).toEqual(["record 1", "clear 1"])
  })
}

// Beside the mod, while the disk refuses saves, the mod refuses a covered Send's write request
// having written nothing. The failed save posts nothing and leaves the record as the Stop's cover
// made it, so no frame hands the Send over again, and it gets the cover's cannot-tell reply once
// its bound has passed. Control: a refusal whose save fails, posted all the same.
for (const [name, labels] of [
  ["", []],
  [", after a redelivered frame", ["redeliver@0.1"]],
] as const) {
  test(`beside the mod, a refusal that wrote nothing of a covered Send, whose save the disk refuses, leaves it unknown${name}, and it gets the cannot-tell reply at its bound`, async () => {
    const variant = { kind: "plain", mode: "mod-prompt" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "stop-save-fails@0.1",
      "request-not-sent@0.1",
      "saves-land@0.1",
      "stop-answer@0.1",
      ...labels,
      "clock@0.1",
    ])
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const result = await runOrder(order, driver)
    expect(result.observed).toMatchObject({
      written: 0,
      replyPosts: 1,
      dispatch: { writeReceipt: "none", stored: "stop-error" },
    })
    expect(
      driver.dispatch.posts
        .filter((post) => post.route === "reply")
        .map(({ body: { reason } }) => reason),
    ).toEqual(["transcript_unread"])
    expect(driver.dispatch.handoffs).toEqual(["record 1", "clear 1"])
  })
}

// In a pane, a write that ended unanswered leaves the record handed with its write unknown, and a
// restart keeps it so: a Stop after the restart withdraws nothing and leaves the Send unknown, and
// the cannot-tell reply posts once the bound has passed. Control: a restart that reads such a
// record as one never handed over, which a Stop withdraws.
test("in a pane, a Stop after a restart within the bound leaves a Send whose write ended unanswered unknown, and it gets the cannot-tell reply at its bound", async () => {
  const variant = { kind: "plain", mode: "bridge" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "write-unanswered@0.1",
    "restart-within-bound@0.1",
    "stop@1.1",
    "stop-answer@1.1",
    "clock@1.1",
  ])
  const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
  expect(result.observed).toMatchObject({
    written: 0,
    replyPosts: 1,
    dispatch: { writeReceipt: "none" },
  })
})

// Beside the bridge that takes receipts, which the plugin reaches through its own inbox notifier,
// the session keeps each reservation's receipt and no records. A Send the bridge answers taken
// gets its write receipt at the bridge's settled line. The bridge keeps a line queued whatever
// becomes of the connection it came on, and outlives the plugin, so a line whose connection ended
// unanswered is still the bridge's after a restart, and a Stop then withdraws it untaken and names
// it. Control: a restart that leaves that line's Send unknown, as beside a bridge that keeps no
// queue.
for (const [name, labels, observed] of [
  [
    "a Send the bridge answers taken gets its write receipt at the settled line",
    ["write@0.1"],
    { written: 1, replyPosts: 0, dispatch: { writeReceipt: "written" } },
  ],
  [
    "a Stop after a restart withdraws a line the bridge still holds from before it, and names it",
    ["write-unanswered@0.1", "restart-within-bound@0.1", "stop@1.1", "stop-answer@1.1", "pass@1.1"],
    { written: 0, replyPosts: 0, dispatch: { stored: "withdrawn" } },
  ],
] as const) {
  test(`beside a bridge that takes receipts, ${name}`, async () => {
    const variant = { kind: "plain", mode: "receipts" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      ...labels,
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject(observed)
  })
}

// Beside the bridge that takes receipts, Claude Code takes the line under a row id of its own,
// whose save in this session fails. Claude Code has the Send, so its take stands: the plugin
// reports it taken with its row unsaved, and once the bridge's settled line saves the row its
// written receipt replaces that report. A Stop after the take withdraws nothing of it, names
// nothing, and posts no error reply. Control: the failed row save recording no take, as before.
for (const [name, labels, stops] of [
  ["", [], 0],
  [", and a Stop after it names nothing", ["stop@0.1", "stop-answer@0.1"], 1],
] as const) {
  test(`beside a bridge that takes receipts, a Send taken under a row whose save fails keeps its take and shows taken until its row is saved${name}`, async () => {
    const variant = { kind: "plain", mode: "receipts" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "taken-row-unsaved@0.1",
      ...labels,
    ])
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const result = await runOrder(order, driver)
    expect(result.observed).toMatchObject({
      sees: "delivered",
      written: 1,
      replyPosts: 0,
      dispatch: { writeReceipt: "written", stored: "none" },
    })
    expect(
      driver.dispatch.posts
        .filter((post) => post.route === "written")
        .map(({ body: { taken } }) => taken ?? null),
    ).toEqual([{ reason: "row_unsaved" }, null])
    expect(
      driver.dispatch.posts
        .filter((post) => post.route === "stop-answer")
        .map(({ body: { withdrawn_attempts: named } }) => named),
    ).toEqual(Array.from({ length: stops }, () => []))
  })
}

// Beside the bridge that takes receipts, a line the bridge refuses having written nothing of it
// gives the hand-over back, so a redelivered frame hands the Send over again, which is written
// once. A Stop after that refusal withdraws the reserved Send by its record, and where the Stop's
// save fails it keeps the withdrawal, which a later save lands: a frame redelivered before
// Dispatch answers the Stop reads it and hands nothing over, the Stop's answer names it, and the
// Send never runs, past a restart too. Control: a Stop's save that fails and takes its withdrawal
// back.
for (const [name, labels, observed, inputs] of [
  [
    "a redelivered frame hands the Send over again, which is written once",
    ["redeliver@0.1", "write@0.1"],
    { written: 1, dispatch: { writeReceipt: "written" } },
    2,
  ],
  [
    "a Stop whose save fails keeps its withdrawal, names it once a save lands, and the Send never runs",
    [
      "stop-save-fails@0.1",
      "saves-land@0.1",
      "redeliver@0.1",
      "stop-answer@0.1",
      "restart@0.1",
      "pass@1.1",
    ],
    { sees: "not-run", written: 0, dispatch: { stored: "withdrawn" } },
    1,
  ],
] as const) {
  test(`beside a bridge that takes receipts, after the bridge refused a line having written nothing of it, ${name}`, async () => {
    const variant = { kind: "plain", mode: "receipts" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      "line-refused@0.1",
      ...labels,
    ])
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const result = await runOrder(order, driver)
    expect(result.observed).toMatchObject(observed)
    expect(driver.nativeInputs).toHaveLength(inputs)
  })
}

// In a pane whose released bridge writes each row under an id of its own, only the row's words tie
// it to the Send. A Send the bridge answers taken takes the row of its words, and gets its write
// receipt. A Send whose write may have run unseen, its line left unanswered or a restart cutting
// it short, is handed over again by no frame, since that bridge guards no second write: within
// the bound a frame of it asks nothing, and once the bound has passed a frame posts the
// cannot-tell reply at its recovery's answer. Controls: a plugin that hands such a Send over again
// within its bound beside the released bridge, and one whose bound never passes.
for (const [name, labels, observed] of [
  [
    "a Send the bridge answered taken takes the row of its words",
    ["write@0.1", "reply(0/written/1)"],
    { written: 1, replyPosts: 0, dispatch: { writeReceipt: "written" } },
  ],
  [
    "a Send whose line was left unanswered gets the cannot-tell reply at its bound",
    ["write-unanswered@0.1", "redeliver@0.1", "clock@0.1"],
    { written: 0, replyPosts: 1, dispatch: { writeReceipt: "none" } },
  ],
  [
    "a Send a restart within its bound cut short gets the cannot-tell reply at its bound",
    ["restart-within-bound@0.1", "redeliver@1.1", "clock@1.1"],
    { written: 0, replyPosts: 1, dispatch: { writeReceipt: "none" } },
  ],
  [
    "a Send a restart past its bound cut short gets the cannot-tell reply at its frame",
    ["restart@0.1", "redeliver@1.1", "recover(1/recover/1)"],
    { written: 0, replyPosts: 1, dispatch: { writeReceipt: "none" } },
  ],
] as const) {
  test(`in a pane whose released bridge writes each row under an id of its own, ${name}`, async () => {
    const variant = { kind: "plain", mode: "released" } as const
    const order = labelledOrder({ host: "claude", ...variant }, [
      "frame@0.1",
      "accept(0/accept/1)",
      "answer(0/accept/1)",
      ...labels,
    ])
    const result = await runOrder(order, await ClaudeOrderDriver.start(variant, directory))
    expect(result.observed).toMatchObject(observed)
  })
}

// In a pane whose released bridge writes each row under an id of its own, the bridge's answer that
// Claude Code did not take a line it may already have written tells as little as no answer: the
// record stays handed with its write unknown, a redelivered frame hands the Send over no second
// time, and it gets the cannot-tell reply once the bound has passed. Control: the plugin's match
// of the bridge's not-taken text one character off, so the answer reads as a plain refusal.
test("in a pane whose released bridge writes each row under an id of its own, a Send whose line the bridge answered not taken after its write is handed over no second time, and gets the cannot-tell reply at its bound", async () => {
  const variant = { kind: "plain", mode: "released" } as const
  const order = labelledOrder({ host: "claude", ...variant }, [
    "frame@0.1",
    "accept(0/accept/1)",
    "answer(0/accept/1)",
    "write-not-taken@0.1",
    "redeliver@0.1",
    "clock@0.1",
  ])
  const driver = await ClaudeOrderDriver.start(variant, directory)
  const result = await runOrder(order, driver)
  expect(result.observed).toMatchObject({
    written: 0,
    replyPosts: 1,
    dispatch: { writeReceipt: "none", stored: "stop-error" },
  })
  expect(
    driver.dispatch.posts
      .filter((post) => post.route === "reply")
      .map(({ body: { reason } }) => reason),
  ).toEqual(["transcript_unread"])
  expect(driver.nativeInputs).toHaveLength(1)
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

/** The sequence number of the `ordinal`th request of `route` that process `generation` sent for
 *  the message's first attempt, as an order names it (`accept(0/accept/1)`, `runOrder`). */
function requestOf(
  dispatch: ClaudeOrderDriver["dispatch"],
  generation: number,
  route: "accept" | "recover" | "reply",
  ordinal = 1,
): number {
  const request = dispatch.posts.filter(
    (post) =>
      post.generation === generation && post.route === route && post.attempt === dispatch.attempt,
  )[ordinal - 1]
  if (request === undefined) {
    throw new Error(`no ${generation}/${route}/${ordinal} has arrived at Dispatch`)
  }
  return request.sequence
}

// A Stop withdrew a Send while its accept was open, and the Stop's answer never reached Dispatch.
// Once that answer's window has ended, the first recovery pass finds the attempt accepted and
// unsettled and posts the Stop's error reply, which Dispatch stores. The process dies before
// Dispatch's answer to that reply reaches it: the dead process's request is never answered, so
// it never saves the record that Dispatch holds the attempt's outcome, and the turn file keeps
// the attempt reserved. The restarted process starts from exactly the bytes that death left. Its
// recovery pass reads Dispatch's answer that the attempt is settled, saves that record and posts
// no second error reply. The outcome is the one the shared table gives the same order without
// the death: Dispatch stores the Stop's error once, and the person sees the Send failed.
for (const variant of CLAUDE_ORDER_VARIANTS) {
  test(`a Stop error reply Dispatch stored after the answer window, whose receipt the process died before saving, is not posted again after the restart (${variant.kind}/${variant.mode})`, async () => {
    const expected = expectedOutcome(
      labelledOrder({ host: "claude", ...variant }, [
        "frame@0.1",
        "stop@0.1",
        "accept(0/accept/1)",
        "answer(0/accept/1)",
      ]),
      "claude",
      variant.kind,
      variant.mode,
    )
    expect(expected).toMatchObject({
      key: `claude/${variant.kind}/${variant.mode}/stop-error/1`,
      expect: { sees: "stop-failed", replyPosts: 1, dispatch: { stored: "stop-error" } },
    })
    const key = handledAttemptKey(ATTEMPT_MESSAGE_ID, 1)
    const stateFile = userTurnStateFile(directory, ATTEMPT_SESSION_ID)
    const driver = await ClaudeOrderDriver.start(variant, directory)
    const { dispatch } = driver
    try {
      // The Send's frame, the person's Stop while its accept is open, then the accept's commit
      // and answer: the session holds the attempt reserved and withdrawn.
      await driver.frame()
      await driver.flush()
      dispatch.pressStop()
      await driver.stop()
      await driver.flush()
      expect(dispatch.commitAccept(requestOf(dispatch, 0, "accept"))).toBe(true)
      await driver.flush()
      expect(dispatch.answerAccept(requestOf(dispatch, 0, "accept"))).toBe(true)
      await driver.flush()
      expect(driver.withdrawnAttempts).toEqual([1])

      // The Stop's answer never reaches Dispatch, and its window ends with no reply posted.
      dispatch.loseStopAnswers()
      await driver.expireStopAnswerWindow()
      await driver.flush()
      expect(dispatch.replyPosts).toBe(0)

      // The first heartbeat after the window posts the owed Stop error, and Dispatch stores it.
      await driver.recoverPass(1)
      await driver.flush()
      expect(dispatch.answerRecover(requestOf(dispatch, 0, "recover"))).toBe(true)
      await driver.flush()
      const reply = requestOf(dispatch, 0, "reply")
      expect(dispatch.commitReply(reply)).toBe(true)
      await driver.flush()
      expect(dispatch.observation().stored).toBe("stop-error")

      // The process dies before Dispatch's answer to that reply reaches it: the turn file holds
      // the attempt reserved, with its withdrawal, and no record that Dispatch holds its outcome.
      const atDeath = readFileSync(stateFile, "utf8")
      const saved = await readUserTurnState(stateFile)
      expect(saved.receipt_states).toEqual([[key, "reserved"]])
      expect(saved.withdrawn?.map(([withdrawn]) => withdrawn)).toEqual([key])
      dispatch.restartProcess()
      await driver.restart()
      await driver.flush()
      // Dispatch's answer to the dead process's reply reaches no process, and the restarted one
      // has written nothing over the bytes the death left.
      expect(dispatch.answerReply(reply)).toBe(true)
      await driver.flush()
      expect(readFileSync(stateFile, "utf8")).toBe(atDeath)

      // The restarted process's first heartbeat reads Dispatch's answer that the attempt is
      // settled and saves that record; a later heartbeat asks Dispatch nothing more.
      await driver.recoverPass(1)
      await driver.flush()
      expect(dispatch.answerRecover(requestOf(dispatch, 1, "recover"))).toBe(true)
      await driver.flush()
      await driver.recoverPass(2)
      await driver.flush()

      expect(dispatch.posts.map((post) => `${post.generation}/${post.route}`)).toEqual([
        "0/accept",
        "0/stop-answer",
        "0/recover",
        "0/reply",
        "1/recover",
      ])
      expect(
        dispatch.posts
          .filter((post) => post.route === "reply")
          .map(({ generation, attempt, body }) => ({ generation, attempt, error: body.error })),
      ).toEqual([{ generation: 0, attempt: 1, error: STOP_WITHDREW_SEND }])
      expect(dispatch.pending).toBe(0)
      expect((await readUserTurnState(stateFile)).receipt_states).toEqual([[key, "confirmed"]])
      expect({
        dispatch: dispatch.observation(),
        written: driver.written,
        cards: driver.cards,
        replyPosts: dispatch.replyPosts,
        commandRuns: driver.commandRuns,
        answers: (await driver.answers()) ?? null,
      }).toEqual({
        dispatch: expected.expect.dispatch,
        written: expected.expect.written,
        cards: expected.expect.cards,
        replyPosts: expected.expect.replyPosts,
        commandRuns: expected.expect.commandRuns,
        answers: expected.expect.answers,
      })
    } finally {
      await driver.close()
    }
  })
}

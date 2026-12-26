import { expect, test } from "bun:test"
import { join } from "node:path"
import type { AgentStreamFrame, AgentStreamMessage } from "@legion/contracts"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { modSession } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { type UserTurnState, userTurnState } from "../src/user-turn-state"
import {
  PANE_SENDER_LEGION,
  PANE_SENDER_NOT_RECORDED,
  running,
  SESSION,
  settle,
  watchRequest,
} from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"
import { type PaneInbox, paneInbox } from "./pane-bridge"

const bridgeDirectory = temporaryDirectories("claude-pane-rows", {
  root: socketRoot("pane-rows.test.ts's pane bridge", (root) =>
    socketPathRefusal(join(root, "claude-pane-rows-XXXXXX", "inbox.sock")),
  ),
})
const stateDirectory = temporaryDirectory("claude-pane-rows-state")

const WORDS = "Ship the release once the checks pass."
const MESSAGE = "55555555-5555-4555-8555-555555555555"

function words(text: string): ModContentBlock[] {
  return [{ text, type: "text" }]
}

function inputRow(
  uuid: string,
  at: number,
  content: readonly ModContentBlock[],
): Extract<ModEvent, { kind: "append" }> {
  return {
    at,
    door: "prompt",
    kind: "append",
    message: { content, role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid,
  }
}

function drawn(frames: readonly AgentStreamFrame[]) {
  return frames
    .flatMap((frame): AgentStreamMessage[] => (frame.kind === "message" ? [frame.message] : []))
    .map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])
}

function router(state: UserTurnState) {
  return createUserTurnRouter({
    dispatch: async () => undefined,
    effortPicked: () => undefined,
    inbox: async () => "taken",
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session: modSession({
      link: { connected: () => false, request: () => Promise.reject(new Error("no mod")) },
      warn: () => undefined,
    }),
    sessionId: () => SESSION,
    state,
    taken: async () => undefined,
    warn: () => undefined,
  })
}

async function writeSend(pane: PaneInbox, body: string, messageId: string): Promise<string> {
  const index = pane.bridge.lines.length
  const sent = pane.paneCards.notification({ content: body, messageId })
  await waitFor(async () => pane.bridge.lines.length > index, "the bridge to read the Send")
  const line = pane.bridge.lines[index]
  if (line === undefined) throw new Error("the bridge read no Send")
  pane.bridge.take(line.id)
  expect(await sent).toBe("taken")
  return line.id
}

function livePane(pane: PaneInbox, state: UserTurnState) {
  const routing = router(state)
  return running(undefined, SESSION, {
    isPane: true,
    observe: (event) => routing.observe(event),
    paneCards: pane.paneCards,
    tagFor: (row) => state.messageOf(row),
  })
}

test("a pane's Send is the person's row, and a hand-written line of its words and Dispatch id takes the stated unknown", async () => {
  const pane = await paneInbox(bridgeDirectory())
  const state = userTurnState(join(stateDirectory, "send.json"), {
    commands: [],
    handled: [],
    rows: [],
  })
  const live = livePane(pane, state)
  try {
    await live.control(SESSION, watchRequest)
    const line = await writeSend(pane, WORDS, MESSAGE)
    await pane.bridge.write({ content: WORDS, id: MESSAGE, message: MESSAGE })
    await pane.wentIn(line, "row-send")
    await pane.wentIn(MESSAGE, "row-hand")
    live.mod.push(
      inputRow("row-send", 1_001, words(WORDS)),
      inputRow("row-hand", 1_002, words(WORDS)),
    )
    await settle()

    expect(drawn(live.frames(SESSION))).toEqual([
      ["u:row-send", MESSAGE, [{ text: WORDS, type: "text" }]],
      [
        "e:row-hand",
        undefined,
        [
          { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
          { text: WORDS, type: "text" },
        ],
      ],
    ])
    expect(state.messageOf("row-hand")).toBeUndefined()
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
  }
})

test("a Send whose saved match is gone after a restart takes the stated unknown", async () => {
  const pane = await paneInbox(bridgeDirectory())
  const state = userTurnState(join(stateDirectory, "restart.json"), {
    commands: [],
    handled: [],
    rows: [{ message_id: "66666666-6666-4666-8666-666666666666", row: "row-saved" }],
  })
  const live = livePane(pane, state)
  try {
    await live.control(SESSION, watchRequest)
    await pane.wentIn("line-the-process-before-wrote", "row-unsaved")
    await pane.wentIn("another-line-the-process-before-wrote", "row-saved")
    live.mod.push(
      inputRow("row-unsaved", 1_001, words(WORDS)),
      inputRow("row-saved", 1_002, words("A Send whose match was saved.")),
    )
    await settle()

    expect(drawn(live.frames(SESSION))).toEqual([
      [
        "e:row-unsaved",
        undefined,
        [
          { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
          { text: WORDS, type: "text" },
        ],
      ],
      [
        "u:row-saved",
        "66666666-6666-4666-8666-666666666666",
        [{ text: "A Send whose match was saved.", type: "text" }],
      ],
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
  }
})

test("a bridge task and a phase reminder are Legion's, and a one-block row no record names takes the stated unknown", async () => {
  const pane = await paneInbox(bridgeDirectory())
  const state = userTurnState(join(stateDirectory, "legion.json"), {
    commands: [],
    handled: [],
    rows: [],
  })
  const live = livePane(pane, state)
  try {
    await live.control(SESSION, watchRequest)
    pane.bridge.task("row-task")
    const reminding = pane.inbox.reminder("Continue the phase.")
    await waitFor(async () => pane.bridge.lines.length === 1, "the bridge to read the reminder")
    const reminder = pane.bridge.lines[0]?.id ?? ""
    pane.bridge.take(reminder)
    expect(await reminding).toBe("taken")
    await pane.wentIn(reminder, "row-reminder")
    await pane.stranger("row-stranger")
    live.mod.push(
      inputRow("row-task", 1_001, words("Implement LINUX-1.")),
      inputRow("row-reminder", 1_002, words("Continue the phase.")),
      inputRow("row-stranger", 1_003, words("Implement LINUX-1.")),
    )
    await settle()

    expect(drawn(live.frames(SESSION))).toEqual([
      [
        "e:row-task",
        undefined,
        [
          { text: `${PANE_SENDER_LEGION}:`, type: "text" },
          { text: "Implement LINUX-1.", type: "text" },
        ],
      ],
      [
        "e:row-reminder",
        undefined,
        [
          { text: `${PANE_SENDER_LEGION}:`, type: "text" },
          { text: "Continue the phase.", type: "text" },
        ],
      ],
      [
        "e:row-stranger",
        undefined,
        [
          { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
          { text: "Implement LINUX-1.", type: "text" },
        ],
      ],
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
  }
})

test("beside an older bridge a task, which no report names, takes the stated unknown", async () => {
  const pane = await paneInbox(bridgeDirectory(), undefined, "older")
  const state = userTurnState(join(stateDirectory, "older.json"), {
    commands: [],
    handled: [],
    rows: [],
  })
  const live = livePane(pane, state)
  const row = inputRow("row-task", 1_001, words("Implement LINUX-1."))
  try {
    await live.control(SESSION, watchRequest)
    await waitFor(
      async () => pane.paneCards.reported(row) === undefined,
      "the older bridge's refusal of the watch",
    )
    live.mod.push(row)
    await settle()

    expect(drawn(live.frames(SESSION))).toEqual([
      [
        "e:row-task",
        undefined,
        [
          { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
          { text: "Implement LINUX-1.", type: "text" },
        ],
      ],
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
  }
})

test("a Send whose report comes after its row is still the person's row", async () => {
  const pane = await paneInbox(bridgeDirectory())
  const state = userTurnState(join(stateDirectory, "late.json"), {
    commands: [],
    handled: [],
    rows: [],
  })
  const live = livePane(pane, state)
  try {
    await live.control(SESSION, watchRequest)
    const line = await writeSend(pane, WORDS, MESSAGE)
    live.mod.push(inputRow("row-late", 1_001, words(WORDS)))
    await settle()
    expect(drawn(live.frames(SESSION))).toEqual([])
    pane.bridge.input(line, "row-late")
    await waitFor(async () => drawn(live.frames(SESSION)).length === 1, "the row its report named")

    expect(drawn(live.frames(SESSION))).toEqual([
      ["u:row-late", MESSAGE, [{ text: WORDS, type: "text" }]],
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
  }
})

import { expect, test } from "bun:test"
import { appendFile, readdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { renderInbound } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { followRollout } from "../src/codex/codex-history"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  inboxContext,
  putInbox,
  recordQueued,
  takeInbox,
} from "../src/codex/codex-inbox"
import { codexTakes } from "../src/codex/codex-takes"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import type { UserTurnRouter } from "../src/user-turn-router"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"
import { writeReceipts } from "../src/write-receipts"
import { personPostFrame, personSendFrame } from "./dispatch-frames"

const scratch = temporaryDirectories("codex-write-receipts")

const SESSION = "019bff36-a138-7711-84e7-8179c9080710"
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const POST = "44444444-4444-4444-8444-444444444444"
const BODY = "the stored words"
const POST_BODY = "the post's stored words"
const RECEIPT = { id: MESSAGE, attempt: 1, input: { actor: { id: SESSION, kind: "session" } } }

function sendFrame(): string {
  return personSendFrame({ session: SESSION, eventId: "evt-send", messageId: MESSAGE, body: BODY })
}

function line(type: string, payload: Record<string, unknown>): string {
  return `${JSON.stringify({ timestamp: "2026-12-29T00:00:00.000Z", type, payload })}\n`
}

function clientIdNow(): string {
  const time = Date.now().toString(16).padStart(12, "0")
  return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
}

function queuedRow(id: string, text: string, clientId = clientIdNow()): string {
  return line("event_msg", {
    type: "item_completed",
    item: { type: "UserMessage", id, client_id: clientId, content: [{ type: "text", text }] },
  })
}

function hookRow(id: string, items: readonly CodexInboxItem[]): string {
  return line("response_item", {
    type: "message",
    id,
    role: "developer",
    content: [{ type: "input_text", text: inboxContext(items) }],
    internal_chat_message_metadata_passthrough: {
      content_item_kinds: ["hooks.additional_context"],
    },
  })
}

function turnEndedRow(turn: string): string {
  return line("event_msg", { type: "task_complete", turn_id: turn })
}

interface StandInDispatch {
  readonly accepts: { readonly resource: string; readonly input: Record<string, unknown> }[]
  readonly receipts: { readonly id: string; readonly attempt: number; readonly input: unknown }[]
  readonly failures: Error[]
  readonly dispatch: () => Promise<DispatchClient>
}

function standInDispatch(promises: boolean, body = BODY): StandInDispatch {
  const accepts: StandInDispatch["accepts"] = []
  const receipts: StandInDispatch["receipts"] = []
  const failures: Error[] = []
  const client = {
    acceptMessageDelivery: async (id: string, attempt: number, input: Record<string, unknown>) => {
      accepts.push({ resource: "message", input })
      return {
        body,
        delivery: "steer",
        message_id: id,
        attempt,
        ...(promises && input["writeReceipt"] === "required" ? { write_receipt: "pending" } : {}),
      }
    },
    acceptCommentDelivery: async (id: string, _attempt: number, input: Record<string, unknown>) => {
      accepts.push({ resource: "comment", input })
      return { body: POST_BODY, delivery: "steer", comment_id: id }
    },
    recordMessageWritten: async (id: string, attempt: number, input: unknown) => {
      receipts.push({ id, attempt, input })
      const failure = failures.shift()
      if (failure !== undefined) throw failure
      return { body: BODY, delivery: "steer", message_id: id, attempt, write_receipt: "written" }
    },
  } as unknown as DispatchClient
  return { accepts, receipts, failures, dispatch: async () => client }
}

async function codexHost(
  directory: string,
  dispatch: StandInDispatch,
  deliver: "queue" | "hook" = "queue",
) {
  const journal = join(directory, "rollout.jsonl")
  const inbox = codexInboxDirectory(directory, SESSION)
  const warnings: string[] = []
  const warn = (text: string): void => {
    warnings.push(text)
  }
  const receipts = writeReceipts(directory, warn)
  const takes = codexTakes(directory, warn, receipts)
  const follower = followRollout({
    inboxDirectory: inbox,
    onEvent: (event) => takes.observe(event),
    path: journal,
    stream: undefined,
    warn,
  })
  const stateFile = userTurnStateFile(directory, SESSION)
  const state = userTurnState(stateFile, await readUserTurnState(stateFile))
  const delivered: string[] = []
  let router: UserTurnRouter | undefined
  const start = (): UserTurnRouter => {
    router ??= createCodexUserTurnRouter({
      ask: async () => {
        throw new Error("the host received a side question")
      },
      deliver: async (item) => {
        delivered.push(item.content)
        if (deliver === "queue") recordQueued(inbox, item.content, item)
        else await putInbox(inbox, item)
      },
      dispatch: dispatch.dispatch,
      receipts,
      reply: async () => undefined,
      sessionId: () => SESSION,
      state,
      taken: async () => undefined,
      warn,
    })
    return router
  }
  return {
    delivered,
    inbox,
    warnings,
    start,
    read: () => follower.read(),
    stop: () => follower.stop(),
    idle: () => start().idle(),
    async route(raw: string): Promise<void> {
      const turn = await start().prepare(
        renderInbound(raw, SESSION),
        () => undefined,
        () => undefined,
      )
      if (turn === undefined) throw new Error("the router took no turn")
      await turn.handoff()
    },
  }
}

async function promisedReceipts(directory: string): Promise<string[]> {
  return await readdir(join(directory, "turns", `${SESSION}.promised`)).catch(() => [])
}

async function rollout(directory: string): Promise<(row: string) => Promise<void>> {
  const journal = join(directory, "rollout.jsonl")
  await writeFile(journal, "")
  return (row) => appendFile(journal, row)
}

test("a Send's accept asks Dispatch for a write receipt, and a post's accept asks none and gets no receipt", async () => {
  const directory = scratch()
  const write = await rollout(directory)
  const dispatch = standInDispatch(true)
  const host = await codexHost(directory, dispatch)
  try {
    await host.route(sendFrame())
    await host.route(
      personPostFrame({ session: SESSION, eventId: "evt-post", postId: POST, body: POST_BODY }),
    )
    expect(dispatch.accepts).toEqual([
      { resource: "message", input: expect.objectContaining({ writeReceipt: "required" }) },
      { resource: "comment", input: expect.not.objectContaining({ writeReceipt: "required" }) },
    ])
    await write(queuedRow("post-row", POST_BODY))
    await write(queuedRow("send-row", BODY))
    await host.read()
    await until("the Send's receipt", () => dispatch.receipts.length === 1)
    await write(turnEndedRow("turn-1"))
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([RECEIPT])
  } finally {
    host.stop()
  }
})

test("no receipt goes before the Send's row is in the rollout, and one goes once it is, sent once across a restart", async () => {
  const directory = scratch()
  const write = await rollout(directory)
  const dispatch = standInDispatch(true)
  const host = await codexHost(directory, dispatch)
  try {
    await host.route(sendFrame())
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([])
    await write(queuedRow("typed-row", "words typed at the terminal", clientIdNow()))
    await write(turnEndedRow("turn-1"))
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([])
    await write(queuedRow("send-row", BODY))
    await host.read()
    await until("the Send's receipt", () => dispatch.receipts.length === 1)
    await write(queuedRow("send-row-again", BODY))
    await write(turnEndedRow("turn-2"))
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([RECEIPT])
  } finally {
    host.stop()
  }
  const restarted = await codexHost(directory, dispatch)
  try {
    await restarted.read()
    restarted.start()
    await restarted.idle()
    expect(dispatch.receipts).toEqual([RECEIPT])
    expect(restarted.warnings).toEqual([])
  } finally {
    restarted.stop()
  }
})

test("an accept answered without write_receipt, as a Dispatch older than receipts answers, gives no receipt", async () => {
  const directory = scratch()
  const write = await rollout(directory)
  const dispatch = standInDispatch(false)
  const host = await codexHost(directory, dispatch)
  try {
    await host.route(sendFrame())
    expect(dispatch.accepts).toEqual([
      { resource: "message", input: expect.objectContaining({ writeReceipt: "required" }) },
    ])
    await write(queuedRow("send-row", BODY))
    await write(turnEndedRow("turn-1"))
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([])
  } finally {
    host.stop()
  }
  const restarted = await codexHost(directory, dispatch)
  try {
    await restarted.read()
    restarted.start()
    await restarted.idle()
    expect(dispatch.receipts).toEqual([])
  } finally {
    restarted.stop()
  }
})

test("a restart sends the receipt of an open promise whose row reached the rollout while the session was down", async () => {
  const directory = scratch()
  const write = await rollout(directory)
  const dispatch = standInDispatch(true)
  const host = await codexHost(directory, dispatch)
  try {
    await host.route(sendFrame())
    await host.idle()
  } finally {
    host.stop()
  }
  await write(queuedRow("send-row", BODY))
  expect(dispatch.receipts).toEqual([])
  const restarted = await codexHost(directory, dispatch)
  try {
    await restarted.read()
    restarted.start()
    await until("the restored promise's receipt", () => dispatch.receipts.length === 1)
    await restarted.idle()
    expect(dispatch.receipts).toEqual([RECEIPT])
  } finally {
    restarted.stop()
  }
})

test("a take whose row never reached the rollout sends no receipt, before or after a restart", async () => {
  const directory = scratch()
  const write = await rollout(directory)
  const dispatch = standInDispatch(true)
  const host = await codexHost(directory, dispatch)
  try {
    await host.route(sendFrame())
    await write(queuedRow("typed-row", "other words", clientIdNow()))
    await write(turnEndedRow("turn-1"))
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([])
  } finally {
    host.stop()
  }
  const restarted = await codexHost(directory, dispatch)
  try {
    await restarted.read()
    restarted.start()
    await write(turnEndedRow("turn-2"))
    await restarted.read()
    await restarted.idle()
    expect(dispatch.receipts).toEqual([])
  } finally {
    restarted.stop()
  }
})

test("a Send the hook handed Codex mid-turn is receipted at its context row, not at the hook's take", async () => {
  const directory = scratch()
  const write = await rollout(directory)
  const dispatch = standInDispatch(true)
  const host = await codexHost(directory, dispatch, "hook")
  try {
    await host.route(sendFrame())
    const taken = await takeInbox(host.inbox, "hook")
    expect(taken.map(({ item }) => item.dispatchMessageId)).toEqual([MESSAGE])
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([])
    await write(
      hookRow(
        "hook-row",
        taken.map(({ item }) => item),
      ),
    )
    await host.read()
    await until("the hook-given Send's receipt", () => dispatch.receipts.length === 1)
    expect(dispatch.receipts).toEqual([RECEIPT])
  } finally {
    host.stop()
  }
})

test("a receipt that fails is kept and sent again with no turn to end, and not after it lands", async () => {
  const directory = scratch()
  const write = await rollout(directory)
  const dispatch = standInDispatch(true)
  dispatch.failures.push(new Error("Dispatch could not be reached"))
  const host = await codexHost(directory, dispatch)
  try {
    await host.route(sendFrame())
    await write(queuedRow("send-row", BODY))
    await host.read()
    await until("the receipt sent again", () => dispatch.receipts.length === 2)
    await host.idle()
    expect(host.warnings).toEqual([
      expect.stringContaining(`the write receipt of Dispatch message ${MESSAGE}`),
    ])
    await write(turnEndedRow("turn-1"))
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([RECEIPT, RECEIPT])
  } finally {
    host.stop()
  }
})

test("a receipt Dispatch refuses is dropped and not sent again, nor after a restart", async () => {
  const directory = scratch()
  const write = await rollout(directory)
  const dispatch = standInDispatch(true)
  dispatch.failures.push(
    new DispatchServiceError("WRITE_RECEIPT_UNACCEPTED", 409, "no session accepted attempt 1"),
  )
  const host = await codexHost(directory, dispatch)
  try {
    await host.route(sendFrame())
    await write(queuedRow("send-row", BODY))
    await host.read()
    await until("the refused receipt", () => dispatch.receipts.length === 1)
    await write(turnEndedRow("turn-1"))
    await host.read()
    await host.idle()
    expect(dispatch.receipts).toEqual([RECEIPT])
  } finally {
    host.stop()
  }
  const restarted = await codexHost(directory, dispatch)
  try {
    await restarted.read()
    restarted.start()
    await restarted.idle()
    expect(dispatch.receipts).toEqual([RECEIPT])
  } finally {
    restarted.stop()
  }
})

test("a Send whose body starts with / runs as a command: its accept asks no receipt, it keeps no promise, and nothing is written", async () => {
  const directory = scratch()
  await rollout(directory)
  const words = "/work/src/foo.ts is broken"
  const dispatch = standInDispatch(true, words)
  const host = await codexHost(directory, dispatch)
  try {
    await host.route(
      personSendFrame({ session: SESSION, eventId: "evt-send", messageId: MESSAGE, body: words }),
    )
    await host.idle()
    expect(dispatch.accepts).toEqual([
      { resource: "message", input: expect.not.objectContaining({ writeReceipt: "required" }) },
    ])
    expect(host.delivered).toEqual([])
    expect(await promisedReceipts(directory)).toEqual([])
    expect(dispatch.receipts).toEqual([])
  } finally {
    host.stop()
  }
})

test("a Send's promise is kept at its accept, before its handoff runs", async () => {
  const directory = scratch()
  await rollout(directory)
  const dispatch = standInDispatch(true)
  const host = await codexHost(directory, dispatch)
  try {
    const turn = await host.start().prepare(
      renderInbound(sendFrame(), SESSION),
      () => undefined,
      () => undefined,
    )
    expect(turn?.acceptedKind).toBe("plain")
    expect(host.delivered).toEqual([])
    expect(await promisedReceipts(directory)).toEqual([
      `${encodeURIComponent(`${MESSAGE}#1`)}.json`,
    ])
  } finally {
    host.stop()
  }
})

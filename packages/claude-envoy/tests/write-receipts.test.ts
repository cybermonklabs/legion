import { expect, test } from "bun:test"
import { readdir } from "node:fs/promises"
import { join } from "node:path"
import {
  type DispatchClient,
  DispatchProxyRefusalError,
  DispatchServiceError,
} from "@legion/envoy-client/dispatch-http"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { writeReceipts } from "../src/write-receipts"

const scratch = temporaryDirectories("write-receipts")

const MESSAGE = "33333333-3333-4333-8333-333333333333"

interface Sent {
  readonly id: string
  readonly attempt: number
  readonly actor: string
}

function standInDispatch() {
  const sent: Sent[] = []
  const failures: Error[] = []
  const reach = { down: false }
  const client = {
    recordMessageWritten: async (
      id: string,
      attempt: number,
      input: { readonly actor: { readonly id: string } },
    ) => {
      sent.push({ id, attempt, actor: input.actor.id })
      if (reach.down) throw new Error("Dispatch is down")
      const failure = failures.shift()
      if (failure !== undefined) throw failure
      return { message_id: id, attempt, write_receipt: "written" }
    },
  } as unknown as DispatchClient
  return { sent, failures, reach, dispatch: async () => client }
}

async function keptReceipts(directory: string, session: string): Promise<string[]> {
  return await readdir(join(directory, "turns", `${session}.promised`)).catch(() => [])
}

test("a receipt goes only for the session being served, and a session served again sends its own", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const ledger = writeReceipts(directory, () => undefined)
  let serving = "ses_a"
  await ledger.serve(() => serving, dispatch.dispatch)
  await ledger.promise({ sessionId: "ses_a", messageId: MESSAGE, attempt: 1 })
  await ledger.promise({ sessionId: "ses_b", messageId: "other", attempt: 1 })
  serving = "ses_b"
  ledger.written(MESSAGE)
  await ledger.idle()
  expect(dispatch.sent).toEqual([])

  ledger.written("other")
  await ledger.idle()
  expect(dispatch.sent).toEqual([{ id: "other", attempt: 1, actor: "ses_b" }])

  serving = "ses_a"
  ledger.retry()
  await ledger.idle()
  expect(dispatch.sent).toEqual([
    { id: "other", attempt: 1, actor: "ses_b" },
    { id: MESSAGE, attempt: 1, actor: "ses_a" },
  ])
})

test.each([
  { code: "STATE_INVALID", status: 400 },
  { code: "ACTOR_SESSION_MISMATCH", status: 403 },
  { code: "BROKER_TOKEN_NOT_ACTIVE", status: 401 },
  { code: "INTERNAL", status: 500 },
])(
  "a receipt Dispatch answers $code is kept and sent again by itself, with no turn to end",
  async ({ code, status }) => {
    const directory = scratch()
    const dispatch = standInDispatch()
    dispatch.failures.push(new DispatchServiceError(code, status, `refused with ${code}`))
    const ledger = writeReceipts(directory, () => undefined)
    await ledger.serve(() => "ses_a", dispatch.dispatch)
    await ledger.promise({ sessionId: "ses_a", messageId: MESSAGE, attempt: 1 })
    ledger.written(MESSAGE)
    await until("the receipt sent again", () => dispatch.sent.length === 2)
    await ledger.idle()
    expect(await keptReceipts(directory, "ses_a")).toEqual([])
  },
)

test("a proxy's refusal that names a final code is kept and sent again, since Dispatch never judged the receipt", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  dispatch.failures.push(
    new DispatchProxyRefusalError("ACCEPT_FORBIDDEN", 403, "the proxy refused the request"),
  )
  const ledger = writeReceipts(directory, () => undefined)
  await ledger.serve(() => "ses_a", dispatch.dispatch)
  await ledger.promise({ sessionId: "ses_a", messageId: MESSAGE, attempt: 1 })
  ledger.written(MESSAGE)
  await until("the receipt sent again", () => dispatch.sent.length === 2)
  await ledger.idle()
  expect(await keptReceipts(directory, "ses_a")).toEqual([])
})

test.each([
  { code: "WRITE_RECEIPT_UNACCEPTED", status: 409 },
  { code: "ACCEPT_FORBIDDEN", status: 403 },
  { code: "DELIVERY_NOT_FOUND", status: 404 },
  { code: "MESSAGE_NOT_FOUND", status: 404 },
])(
  "a receipt Dispatch refuses with $code is dropped and not sent again, nor after a restart",
  async ({ code, status }) => {
    const directory = scratch()
    const dispatch = standInDispatch()
    dispatch.failures.push(new DispatchServiceError(code, status, `refused with ${code}`))
    const warnings: string[] = []
    const ledger = writeReceipts(directory, (text) => warnings.push(text))
    await ledger.serve(() => "ses_a", dispatch.dispatch)
    await ledger.promise({ sessionId: "ses_a", messageId: MESSAGE, attempt: 1 })
    ledger.written(MESSAGE)
    await ledger.idle()
    ledger.retry()
    await ledger.idle()
    expect(dispatch.sent.length).toBe(1)
    expect(warnings).toEqual([expect.stringContaining("so it is not sent again")])
    expect(await keptReceipts(directory, "ses_a")).toEqual([])

    const restarted = writeReceipts(directory, () => undefined)
    await restarted.serve(() => "ses_a", dispatch.dispatch)
    restarted.written(MESSAGE)
    await restarted.idle()
    expect(dispatch.sent.length).toBe(1)
  },
)

test("a written row stays known to its open receipt however many other rows follow it, and a row sends only its own receipt", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const ledger = writeReceipts(directory, () => undefined)
  await ledger.serve(() => "ses_a", dispatch.dispatch)
  await ledger.promise({ sessionId: "ses_a", messageId: MESSAGE, attempt: 1 })
  dispatch.reach.down = true
  ledger.written(MESSAGE)
  await ledger.idle()
  for (let row = 0; row < 1_100; row++) ledger.written(`later-${row}`)
  await ledger.idle()
  expect(dispatch.sent.length).toBe(1)
  dispatch.reach.down = false
  ledger.retry()
  await until("the receipt of the row seen first", () => dispatch.sent.length === 2)
  await ledger.idle()
  expect(dispatch.sent).toEqual([
    { id: MESSAGE, attempt: 1, actor: "ses_a" },
    { id: MESSAGE, attempt: 1, actor: "ses_a" },
  ])
  expect(ledger.awaiting()).toEqual([])
})

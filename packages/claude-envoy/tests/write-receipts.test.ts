import { expect, test } from "bun:test"
import { readdir, rm, writeFile } from "node:fs/promises"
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

const POST = "33333333-3333-4333-8333-333333333333"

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
    recordCommentWritten: async (
      id: string,
      attempt: number,
      input: { readonly actor: { readonly id: string } },
    ) => {
      sent.push({ id, attempt, actor: input.actor.id })
      if (reach.down) throw new Error("Dispatch is down")
      const failure = failures.shift()
      if (failure !== undefined) throw failure
      return { comment_id: id, attempt, write_receipt: "written" }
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
  await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  await ledger.promise({ sessionId: "ses_b", commentId: "other", attempt: 1 })
  serving = "ses_b"
  ledger.written(POST)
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
    { id: POST, attempt: 1, actor: "ses_a" },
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
    await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
    ledger.written(POST)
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
  await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  ledger.written(POST)
  await until("the receipt sent again", () => dispatch.sent.length === 2)
  await ledger.idle()
  expect(await keptReceipts(directory, "ses_a")).toEqual([])
})

test.each([
  { code: "WRITE_RECEIPT_UNACCEPTED", status: 409 },
  { code: "ACCEPT_FORBIDDEN", status: 403 },
  { code: "DELIVERY_NOT_FOUND", status: 404 },
  { code: "COMMENT_NOT_FOUND", status: 404 },
])(
  "a receipt Dispatch refuses with $code is dropped and not sent again, nor after a restart",
  async ({ code, status }) => {
    const directory = scratch()
    const dispatch = standInDispatch()
    dispatch.failures.push(new DispatchServiceError(code, status, `refused with ${code}`))
    const warnings: string[] = []
    const ledger = writeReceipts(directory, (text) => warnings.push(text))
    await ledger.serve(() => "ses_a", dispatch.dispatch)
    await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
    ledger.written(POST)
    await ledger.idle()
    ledger.retry()
    await ledger.idle()
    expect(dispatch.sent.length).toBe(1)
    expect(warnings).toEqual([expect.stringContaining("so it is not sent again")])
    expect(await keptReceipts(directory, "ses_a")).toEqual([])

    const restarted = writeReceipts(directory, () => undefined)
    await restarted.serve(() => "ses_a", dispatch.dispatch)
    restarted.written(POST)
    await restarted.idle()
    expect(dispatch.sent.length).toBe(1)
  },
)

test("a written row stays known to its open receipt however many other rows follow it, and a row sends only its own receipt", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const ledger = writeReceipts(directory, () => undefined)
  await ledger.serve(() => "ses_a", dispatch.dispatch)
  await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  dispatch.reach.down = true
  ledger.written(POST)
  await ledger.idle()
  for (let row = 0; row < 1_100; row++) ledger.written(`later-${row}`)
  await ledger.idle()
  expect(dispatch.sent.length).toBe(1)
  dispatch.reach.down = false
  ledger.retry()
  await until("the receipt of the row seen first", () => dispatch.sent.length === 2)
  await ledger.idle()
  expect(dispatch.sent).toEqual([
    { id: POST, attempt: 1, actor: "ses_a" },
    { id: POST, attempt: 1, actor: "ses_a" },
  ])
  expect(ledger.awaiting()).toEqual([])
})

test("a promise whose record cannot be written is written again, so a restart still sends it", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const warnings: string[] = []
  const ledger = writeReceipts(directory, (text) => warnings.push(text))
  await ledger.serve(() => "ses_a", dispatch.dispatch)
  await writeFile(join(directory, "turns"), "a file where the records' directory goes\n")
  await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  expect(warnings).toEqual([expect.stringContaining(`the direct post ${POST}`)])
  expect(await keptReceipts(directory, "ses_a")).toEqual([])

  await rm(join(directory, "turns"))
  ledger.retry()
  await until("the record written again", async () => {
    await ledger.idle()
    return (await keptReceipts(directory, "ses_a")).length === 1
  })
  expect(await keptReceipts(directory, "ses_a")).toEqual([
    `${encodeURIComponent(`${POST}#1`)}.json`,
  ])

  const restarted = writeReceipts(directory, () => undefined)
  await restarted.serve(() => "ses_a", dispatch.dispatch)
  restarted.written(POST)
  await restarted.idle()
  expect(dispatch.sent).toEqual([{ id: POST, attempt: 1, actor: "ses_a" }])
})

test("a row seen before this session's kept receipts are restored still sends its receipt, however many rows follow", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const kept = writeReceipts(directory, () => undefined)
  await kept.serve(() => "ses_a", dispatch.dispatch)
  await kept.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  expect(dispatch.sent).toEqual([])

  const restarted = writeReceipts(directory, () => undefined)
  restarted.written(POST)
  for (let row = 0; row < 1_200; row++) restarted.written(`row-${row}`)
  await restarted.serve(() => "ses_a", dispatch.dispatch)
  await restarted.idle()
  expect(dispatch.sent).toEqual([{ id: POST, attempt: 1, actor: "ses_a" }])
})

test("a promise whose record cannot be written is written again once the host serves another session", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const ledger = writeReceipts(directory, () => undefined)
  let serving = "ses_a"
  await ledger.serve(() => serving, dispatch.dispatch)
  await writeFile(join(directory, "turns"), "a file where the records' directory goes\n")
  await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  expect(await keptReceipts(directory, "ses_a")).toEqual([])

  serving = "ses_b"
  await rm(join(directory, "turns"))
  await until("the record of the session no longer served, written again", async () => {
    ledger.retry()
    await ledger.idle()
    return (await keptReceipts(directory, "ses_a")).length === 1
  })
})

test("a receipt that fails as a thread ends is sent again before the ledger settles", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  dispatch.failures.push(new Error("Dispatch is down"))
  const ledger = writeReceipts(directory, () => undefined)
  await ledger.serve(() => "ses_a", dispatch.dispatch)
  await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  ledger.written(POST)
  await ledger.idle()
  expect(dispatch.sent).toHaveLength(1)

  await ledger.settle(AbortSignal.timeout(5_000))
  expect(dispatch.sent).toHaveLength(2)
  expect(await keptReceipts(directory, "ses_a")).toEqual([])
})

test("the ledger settles within its signal though a receipt's send does not return", async () => {
  const directory = scratch()
  let reached = 0
  const ledger = writeReceipts(directory, () => undefined)
  await ledger.serve(
    () => "ses_a",
    () => {
      reached += 1
      return new Promise<DispatchClient>(() => undefined)
    },
  )
  await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  ledger.written(POST)
  await ledger.settle(AbortSignal.timeout(100))
  expect(reached).toBeGreaterThan(0)
})

test("a row seen before a second session's kept receipts are restored still sends its receipt", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const kept = writeReceipts(directory, () => undefined)
  await kept.serve(() => "ses_b", dispatch.dispatch)
  await kept.promise({ sessionId: "ses_b", commentId: POST, attempt: 1 })

  let serving = "ses_a"
  const host = writeReceipts(directory, () => undefined)
  await host.serve(() => serving, dispatch.dispatch)
  serving = "ses_b"
  host.written(POST)
  for (let row = 0; row < 1_200; row++) host.written(`row-${row}`)
  await until("the receipt of the row the next session's replay reported first", async () => {
    await host.idle()
    return dispatch.sent.length === 1
  })
  expect(dispatch.sent).toEqual([{ id: POST, attempt: 1, actor: "ses_b" }])
})

test("the rows a replay reports are bounded though no session restores its kept receipts", async () => {
  const directory = scratch()
  const ledger = writeReceipts(directory, () => undefined)
  ledger.written(POST)
  for (let row = 0; row < 12_000; row++) ledger.written(`row-${row}`)
  await ledger.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })
  expect(ledger.awaiting()).toEqual([POST])
})

test("a row a kept promise names is held, however many rows a replay reports before a session is served", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const kept = writeReceipts(directory, () => undefined)
  await kept.serve(() => "ses_a", dispatch.dispatch)
  await kept.promise({ sessionId: "ses_a", commentId: POST, attempt: 1 })

  const replay = writeReceipts(directory, () => undefined)
  await replay.idle()
  replay.written(POST)
  for (let row = 0; row < 12_000; row++) replay.written(`row-${row}`)
  await replay.serve(() => "ses_a", dispatch.dispatch)
  await until("the receipt of the row the replay reported first", async () => {
    await replay.idle()
    return dispatch.sent.length === 1
  })
  expect(dispatch.sent).toEqual([{ id: POST, attempt: 1, actor: "ses_a" }])
})

test("a restore that ends for a session no longer served does not forget the served session's rows", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const kept = writeReceipts(directory, () => undefined)
  await kept.serve(() => "ses_b", dispatch.dispatch)
  await kept.promise({ sessionId: "ses_b", commentId: "other", attempt: 1 })

  let serving = "ses_a"
  const host = writeReceipts(directory, () => undefined)
  await host.idle()
  const first = host.serve(() => serving, dispatch.dispatch)
  serving = "ses_b"
  host.written(POST)
  for (let row = 0; row < 1_200; row++) host.written(`row-${row}`)
  await first
  await host.promise({ sessionId: "ses_b", commentId: POST, attempt: 1 })
  await until("the receipt of the row the moved session reported first", async () => {
    await host.idle()
    return dispatch.sent.some(({ id }) => id === POST)
  })
})

test("serving a session whose restore already runs waits for that restore", async () => {
  const directory = scratch()
  const dispatch = standInDispatch()
  const kept = writeReceipts(directory, () => undefined)
  await kept.serve(() => "ses_b", dispatch.dispatch)
  await kept.promise({ sessionId: "ses_b", commentId: POST, attempt: 1 })

  let serving = "ses_a"
  const host = writeReceipts(directory, () => undefined)
  await host.serve(() => serving, dispatch.dispatch)
  serving = "ses_b"
  host.written("a row of the session this host moved to")
  await host.serve(() => serving, dispatch.dispatch)
  expect(host.awaiting()).toEqual([POST])
})

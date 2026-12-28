import { expect, test } from "bun:test"
import { appendFile, mkdir, mkdtemp, rename, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import type { ModContentBlock } from "../hooks/mod-protocol"
import type { ModSession } from "../src/mod-session"
import {
  claudeDeliveryReceipt,
  type DeliveryReceipt,
  type DeliveryReceiptAnswer,
  type TakenWithReceipt,
  terminalNotifier,
} from "../src/envoy-channel-server"

const TEXT = "Dispatch message from alice: the migration is approved."
const BLOCKS: readonly ModContentBlock[] = [{ text: TEXT, type: "text" }]
const EVENT = "evt-42"
const UUID = "a0000000-0000-4000-8000-000000000001"
const SESSION = "ses_receipt"

type ShowAnswer = { readonly as: "row"; readonly uuid: string } | { readonly as: "prompt" }

function fakeShow(answer: ShowAnswer): Pick<ModSession, "show" | "showStatus"> {
  return { show: async () => answer, showStatus: async () => {} }
}

function row(fields: Record<string, unknown>): string {
  return JSON.stringify({ sessionId: SESSION, timestamp: new Date().toISOString(), ...fields })
}

function userRow(uuid: string, text: string): string {
  return row({ type: "user", uuid, message: { content: text }, pluginPrompt: { text } })
}

function attachmentRow(uuid: string, text: string): string {
  return row({
    type: "attachment",
    uuid,
    attachment: { type: "hook_success", content: [{ type: "text", text }] },
    rendered: [{ content: text }],
  })
}

async function withTranscript(
  fn: (root: string, transcript: string) => Promise<void>,
): Promise<void> {
  const root = await mkdtemp(join(tmpdir(), "receipt-"))
  const projectDir = join(root, "projects", "abc123")
  await mkdir(projectDir, { recursive: true })
  const transcript = join(projectDir, `${SESSION}.jsonl`)
  try {
    await fn(root, transcript)
  } finally {
    await rm(root, { recursive: true, force: true })
  }
}

// ---------------------------------------------------------------------------
// Without a receipt the notifier resolves as soon as show returns.
// ---------------------------------------------------------------------------

test("without a receipt, terminalNotifier resolves immediately after show", async () => {
  const notifier = terminalNotifier(fakeShow({ as: "row", uuid: UUID }))
  const outcome = await notifier.notification({ content: TEXT, blocks: BLOCKS, eventId: EVENT })
  expect(outcome).toBe("taken")
})

// ---------------------------------------------------------------------------
// With a receipt, terminalNotifier returns TakenWithReceipt immediately.
// The receipt runs concurrently, not blocking the notification queue.
// ---------------------------------------------------------------------------

test("with a receipt, terminalNotifier returns TakenWithReceipt immediately", async () => {
  const gate = Promise.withResolvers<void>()
  const calls: [DeliveryReceiptAnswer, string][] = []
  const receipt: DeliveryReceipt = async (answer, content) => {
    calls.push([answer, content])
    await gate.promise
  }
  const notifier = terminalNotifier(fakeShow({ as: "row", uuid: UUID }), receipt)
  const outcome = await notifier.notification({ content: TEXT, blocks: BLOCKS, eventId: EVENT })
  expect(typeof outcome).toBe("object")
  const taken = outcome as TakenWithReceipt
  expect(taken.taken).toBe("taken")
  expect(calls).toEqual([[{ as: "row", uuid: UUID }, TEXT]])

  let receiptDone = false
  taken.receipt.then(() => { receiptDone = true })
  await Promise.resolve()
  expect(receiptDone).toBe(false)

  gate.resolve()
  await taken.receipt
  expect(receiptDone).toBe(true)
})

test("receipt receives content text, not eventId", async () => {
  const calls: [DeliveryReceiptAnswer, string][] = []
  const receipt: DeliveryReceipt = async (answer, content) => { calls.push([answer, content]) }
  const notifier = terminalNotifier(fakeShow({ as: "prompt" }), receipt)
  const outcome = await notifier.notification({ content: TEXT, blocks: BLOCKS, eventId: EVENT })
  const taken = outcome as TakenWithReceipt
  await taken.receipt
  expect(calls).toEqual([[{ as: "prompt" }, TEXT]])
})

// ---------------------------------------------------------------------------
// Row (busy) path — red then green
// ---------------------------------------------------------------------------

test("RED: row receipt rejects on abort when uuid not yet in transcript", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, attachmentRow("other-uuid", TEXT) + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "row", uuid: UUID }, TEXT)).rejects.toThrow()
  })
})

test("GREEN: row receipt resolves when uuid appears in new bytes", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, attachmentRow("other-uuid", TEXT) + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    await appendFile(transcript, attachmentRow(UUID, TEXT) + "\n")
    await confirm({ as: "row", uuid: UUID }, TEXT)
  })
})

test("GREEN: row receipt finds reconciliation hit from full scan, not just tail", async () => {
  await withTranscript(async (root, transcript) => {
    const lines = [attachmentRow(UUID, TEXT)]
    for (let i = 0; i < 200; i++) lines.push(attachmentRow(`pad-${i}`, "padding"))
    await writeFile(transcript, lines.join("\n") + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    await confirm({ as: "row", uuid: UUID }, TEXT)
  })
})

// ---------------------------------------------------------------------------
// Row path — content verification
// ---------------------------------------------------------------------------

test("RED: row with matching uuid but wrong content is not matched", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, attachmentRow(UUID, "wrong content") + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "row", uuid: UUID }, TEXT)).rejects.toThrow()
  })
})

// ---------------------------------------------------------------------------
// Prompt (idle) path — red then green
// ---------------------------------------------------------------------------

test("RED: prompt receipt rejects on abort when content not in transcript", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, userRow("some-uuid", "unrelated prompt") + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "prompt" }, TEXT)).rejects.toThrow()
  })
})

test("GREEN: prompt receipt resolves when content appears in type=user row", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, userRow("prompt-uuid", TEXT) + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    await confirm({ as: "prompt" }, TEXT)
  })
})

test("GREEN: prompt receipt finds content in pluginPrompt.text", async () => {
  await withTranscript(async (root, transcript) => {
    const line = row({ type: "user", uuid: "pp-uuid", pluginPrompt: { text: TEXT } })
    await writeFile(transcript, line + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    await confirm({ as: "prompt" }, TEXT)
  })
})

test("RED: prompt receipt does not match type=attachment row with same content", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, attachmentRow("att-uuid", TEXT) + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "prompt" }, TEXT)).rejects.toThrow()
  })
})

// ---------------------------------------------------------------------------
// Partial row: incomplete JSON line must not match
// ---------------------------------------------------------------------------

test("RED then GREEN: partial row does not match, complete row does", async () => {
  await withTranscript(async (root, transcript) => {
    const full = attachmentRow(UUID, TEXT)
    const truncated = full.slice(0, Math.floor(full.length / 2))
    await writeFile(transcript, truncated)
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    const pending = confirm({ as: "row", uuid: UUID }, TEXT)
    await appendFile(transcript, full.slice(Math.floor(full.length / 2)) + "\n")
    await pending
  })
})

// ---------------------------------------------------------------------------
// Post-row/pre-ack reconciliation (second crash boundary)
// ---------------------------------------------------------------------------

test("GREEN: post-row/pre-ack: receipt finds existing row on restart", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, attachmentRow(UUID, TEXT) + "\n")
    const first = new AbortController()
    const firstReceipt = claudeDeliveryReceipt(root, SESSION, first.signal)
    await firstReceipt({ as: "row", uuid: UUID }, TEXT)
    first.abort()

    const second = new AbortController()
    const secondReceipt = claudeDeliveryReceipt(root, SESSION, second.signal)
    await secondReceipt({ as: "row", uuid: UUID }, TEXT)
  })
})

// ---------------------------------------------------------------------------
// Malformed, nested, wrong-event, api-request-blob exclusions
// ---------------------------------------------------------------------------

test("RED: malformed JSON does not match", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, `{"type":"attachment","uuid":"${UUID}"` + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "row", uuid: UUID }, TEXT)).rejects.toThrow()
  })
})

test("RED: api-request-blob with matching uuid is excluded by claudeTimelineRow", async () => {
  await withTranscript(async (root, transcript) => {
    const blob = row({
      type: "api-request-blob",
      uuid: UUID,
      attachment: { content: [{ type: "text", text: TEXT }] },
    })
    await writeFile(transcript, blob + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "row", uuid: UUID }, TEXT)).rejects.toThrow()
  })
})

test("RED: sidechain row with matching uuid is excluded", async () => {
  await withTranscript(async (root, transcript) => {
    const sc = row({
      type: "attachment",
      uuid: UUID,
      isSidechain: true,
      attachment: { type: "hook_success", content: [{ type: "text", text: TEXT }] },
    })
    await writeFile(transcript, sc + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "row", uuid: UUID }, TEXT)).rejects.toThrow()
  })
})

test("RED: row from different session is excluded", async () => {
  await withTranscript(async (root, transcript) => {
    const foreign = JSON.stringify({
      sessionId: "other_session",
      type: "attachment",
      uuid: UUID,
      timestamp: new Date().toISOString(),
      attachment: { type: "hook_success", content: [{ type: "text", text: TEXT }] },
    })
    await writeFile(transcript, foreign + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "row", uuid: UUID }, TEXT)).rejects.toThrow()
  })
})

test("RED: agentId row with matching uuid is excluded", async () => {
  await withTranscript(async (root, transcript) => {
    const agent = row({
      type: "attachment",
      uuid: UUID,
      agentId: "sub-agent-1",
      attachment: { type: "hook_success", content: [{ type: "text", text: TEXT }] },
    })
    await writeFile(transcript, agent + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    controller.abort()
    await expect(confirm({ as: "row", uuid: UUID }, TEXT)).rejects.toThrow()
  })
})

// ---------------------------------------------------------------------------
// Cancellation: abort rejects even when the row exists
// ---------------------------------------------------------------------------

test("RED: aborted receipt rejects even with matching row on disk", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, attachmentRow(UUID, TEXT) + "\n")
    const controller = new AbortController()
    controller.abort()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    await expect(confirm({ as: "row", uuid: UUID }, TEXT)).rejects.toThrow()
  })
})

// ---------------------------------------------------------------------------
// Session switch: new abort controller cancels receipt
// ---------------------------------------------------------------------------

test("RED: session switch aborts pending receipt", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, attachmentRow("other-uuid", TEXT) + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    const pending = confirm({ as: "row", uuid: UUID }, TEXT).catch((e: unknown) => e)
    controller.abort()
    const error = await pending
    expect(error).toBeInstanceOf(Error)
  })
})

// ---------------------------------------------------------------------------
// Two deliveries each await independent receipts
// ---------------------------------------------------------------------------

test("two deliveries each await their own receipt independently", async () => {
  const gate1 = Promise.withResolvers<void>()
  const gate2 = Promise.withResolvers<void>()
  const calls: DeliveryReceiptAnswer[] = []
  let idx = 0
  const gates = [gate1, gate2]
  const receipt: DeliveryReceipt = async (answer) => {
    const i = idx++
    calls.push(answer)
    await gates[i]!.promise
  }
  const notifier = terminalNotifier(fakeShow({ as: "row", uuid: "row-a" }), receipt)

  const outcome1 = await notifier.notification({ content: "one", eventId: "e1" })
  const outcome2 = await notifier.notification({ content: "two", eventId: "e2" })
  expect(typeof outcome1).toBe("object")
  expect(typeof outcome2).toBe("object")
  expect(calls).toHaveLength(2)

  const r1 = (outcome1 as TakenWithReceipt).receipt
  const r2 = (outcome2 as TakenWithReceipt).receipt
  let firstDone = false
  let secondDone = false
  r1.then(() => { firstDone = true })
  r2.then(() => { secondDone = true })

  gate2.resolve()
  await r2
  expect(secondDone).toBe(true)
  expect(firstDone).toBe(false)

  gate1.resolve()
  await r1
  expect(firstDone).toBe(true)
})

// ---------------------------------------------------------------------------
// Transcript not yet created — receipt waits then finds it
// ---------------------------------------------------------------------------

test("GREEN: receipt waits for transcript to appear", async () => {
  await withTranscript(async (root, transcript) => {
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    const pending = confirm({ as: "row", uuid: UUID }, TEXT)
    await writeFile(transcript, attachmentRow(UUID, TEXT) + "\n")
    await pending
  })
})

// ---------------------------------------------------------------------------
// Stale cache absence: cached unwritten prompt
// ---------------------------------------------------------------------------

test("RED then GREEN: cached unwritten prompt — content absent then appears", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, userRow("old-uuid", "unrelated old prompt") + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    const pending = confirm({ as: "prompt" }, TEXT)
    await appendFile(transcript, userRow("new-uuid", TEXT) + "\n")
    await pending
  })
})

// ---------------------------------------------------------------------------
// Status kind must not trigger receipt or stall the notification.
// ---------------------------------------------------------------------------

test("GREEN: status kind resolves taken without receipt", async () => {
  const calls: [DeliveryReceiptAnswer, string][] = []
  const receipt: DeliveryReceipt = async (answer, content) => { calls.push([answer, content]) }
  const showStatus = async (): Promise<void> => {}
  const notifier = terminalNotifier(
    { show: async () => ({ as: "row" as const, uuid: UUID }), showStatus },
    receipt,
  )
  const outcome = await notifier.notification({ content: TEXT, status: true })
  expect(outcome).toBe("taken")
  expect(calls).toHaveLength(0)
})

// ---------------------------------------------------------------------------
// Split UTF-8: multi-byte character split across read boundaries.
// The scanner carries partial bytes and reassembles them.
// ---------------------------------------------------------------------------

test("GREEN: split UTF-8 — multi-byte chars across chunk boundary", async () => {
  await withTranscript(async (root, transcript) => {
    const emoji = "\u{1F680}"
    const text = `delivery ${emoji} confirmed`
    const line = attachmentRow(UUID, text)
    const buf = Buffer.from(line + "\n", "utf8")
    const splitPoint = buf.indexOf(Buffer.from(emoji, "utf8")) + 2
    await writeFile(transcript, buf.subarray(0, splitPoint))
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    const pending = confirm({ as: "row", uuid: UUID }, text)
    await appendFile(transcript, buf.subarray(splitPoint))
    await pending
  })
})

// ---------------------------------------------------------------------------
// File replacement: transcript path replaced by a new inode, receipt
// must re-discover and re-scan the new file.
// ---------------------------------------------------------------------------

test("GREEN: file replacement — receipt re-scans new inode", async () => {
  await withTranscript(async (root, transcript) => {
    await writeFile(transcript, attachmentRow("old-uuid", "old content") + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    const pending = confirm({ as: "row", uuid: UUID }, TEXT)
    const replacement = transcript + ".new"
    await writeFile(replacement, attachmentRow(UUID, TEXT) + "\n")
    await rename(replacement, transcript)
    await pending
  })
})

// ---------------------------------------------------------------------------
// Cancellation on owning session switch.
// ---------------------------------------------------------------------------

test("RED: session switch aborts receipt even mid-scan", async () => {
  await withTranscript(async (root, transcript) => {
    const lines: string[] = []
    for (let i = 0; i < 100; i++) lines.push(attachmentRow(`pad-${i}`, `padding ${i}`))
    await writeFile(transcript, lines.join("\n") + "\n")
    const controller = new AbortController()
    const confirm = claudeDeliveryReceipt(root, SESSION, controller.signal)
    const pending = confirm({ as: "row", uuid: UUID }, TEXT).catch((e: unknown) => e)
    controller.abort()
    const error = await pending
    expect(error).toBeInstanceOf(Error)
  })
})

import { expect, test } from "bun:test"
import { readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { addCardMarks } from "@legion/envoy-client/host/card-correlation"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { MOD_MIN_CLAUDE_VERSION } from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { attributeModRow } from "../src/envoy-channel-server"
import { settled } from "./channel-session-harness"

restoreEnvironment(["LEGION_HOST_RECORDS_PROOF_DIR"])

const temporary = temporaryDirectories("mod-record-attribution-")
const cardOf = (mark: string): string => `envoy:\n  mark: ${mark}\n  id: event`

function host() {
  let appends = 0
  const releasedRows: Readonly<Record<string, unknown>> = {
    "message:session:event": { as: "row", uuid: "old-private-record" },
  }
  const engine: WriterHost = {
    async append({ message }) {
      appends++
      return { uuid: `row-${appends}`, message }
    },
    async submit({ text }) {
      return { text }
    },
    async storeGet(key) {
      return releasedRows[key]
    },
    async storeSet() {
      throw new Error("the records remember this message")
    },
    storeDelete: async () => undefined,
    storeKeys: async () => [],
  }
  return { engine, appends: () => appends }
}

test("a restarted mod never answers a delivery from its private repeat store", async () => {
  const f = host()
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => f.engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    attribute: async () => ({ saved: true }),
  })
  writer.turnStarted("busy")
  const result = await writer.writeOnce(f.engine, "event", {
    content: [{ type: "text", text: cardOf("mark") }],
    message: { kind: "card", text: cardOf("mark") },
  })
  expect(result).toEqual({ as: "row", uuid: "row-1" })
  expect(f.appends()).toBe(1)
})

test("two messages under one event id both enter a running turn, and the row that today's release stored for it is still named", async () => {
  const f = host()
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => f.engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    attribute: async () => ({ saved: true }),
  })
  writer.turnStarted("busy")
  const write = (text: string) =>
    writer.writeOnce(f.engine, "event", {
      content: [{ type: "text", text }],
      message: { kind: "card", text },
    })
  expect(await write(cardOf("of-a-session"))).toEqual({ as: "row", uuid: "row-1" })
  expect(await write(cardOf("of-Dispatch"))).toEqual({ as: "row", uuid: "row-2" })
  expect(await write(cardOf("of-a-session"))).toEqual({ as: "row", uuid: "row-1" })
  expect(f.appends()).toBe(2)
  expect(await writer.recordedRow(f.engine, "event")).toBe("old-private-record")
})

test("one event by two routes enters a running turn once, though its cards have other keys", async () => {
  const f = host()
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => f.engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    attribute: async () => ({ saved: true }),
  })
  writer.turnStarted("busy")
  const write = (source: string, dedupeKey: string) => {
    const text = addCardMarks(
      "envoy:\n  id: event\n  from: github\n  summary: the build is green",
      { sessionId: "session", source, eventId: "event", dedupeKey },
      "secret",
    )
    return writer.writeOnce(f.engine, "event", {
      content: [{ type: "text", text }],
      message: { kind: "card", text },
    })
  }
  expect(await write("dispatch", "issue.CORE-1.c1")).toEqual({ as: "row", uuid: "row-1" })
  expect(await write("dispatch", "agent.session.c1")).toEqual({ as: "row", uuid: "row-1" })
  expect(await write("github", "issue.CORE-1.c1")).toEqual({ as: "row", uuid: "row-2" })
  expect(f.appends()).toBe(2)
})

test("equal typed words cannot claim a plugin's awaited person UUID", async () => {
  const f = host()
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => f.engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    attribute: async () => ({ saved: true }),
  })
  await writer.writeMessage(f.engine, {
    content: [{ type: "text", text: "same words" }],
    attributionToken: "owned",
    message: { kind: "person", messageId: "person", text: "same words" },
  })
  expect(
    writer.claimRow([{ type: "text", text: "same words" }], { kind: "composer" }),
  ).toBeUndefined()
  const stamp = writer.claimRow([{ type: "text", text: "same words" }], {
    kind: "plugin",
    name: "claude-envoy",
  })
  expect(stamp?.attributionToken).toBe("owned")
})

test("an event whose row was refused after its prompt was taken is written again", async () => {
  const f = host()
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => f.engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    attribute: async () => ({ saved: true }),
  })
  const content = [{ type: "text", text: "words" }]
  const args = {
    eventId: "event",
    content,
    attributionToken: "owned",
    message: { kind: "person", messageId: "person", text: "words" },
  } as const
  expect(await writer.writeOnce(f.engine, "event", args)).toEqual({ as: "prompt" })
  const claim = writer.claimRow(content, { kind: "plugin", name: "claude-envoy" })
  if (claim === undefined) throw new Error("the prompt's row was not claimed")
  writer.rowRefused(claim)
  writer.turnStarted("busy")
  expect(await writer.writeOnce(f.engine, "event", args)).toEqual({ as: "row", uuid: "row-1" })
  expect(await writer.writeOnce(f.engine, "event", args)).toEqual({ as: "row", uuid: "row-1" })
  expect(f.appends()).toBe(1)
})

test("an event is written again once its conversation was left, since only the stored rows come back", async () => {
  const f = host()
  const held = Promise.withResolvers<void>()
  const engine: WriterHost = {
    ...f.engine,
    async append(input) {
      const row = await f.engine.append(input)
      if (f.appends() === 2) await held.promise
      return row
    },
  }
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    attribute: async () => ({ saved: true }),
  })
  const write = (eventId: string) =>
    writer.writeOnce(engine, eventId, {
      content: [{ type: "text", text: eventId }],
      attributionToken: eventId,
      message: { kind: "person", messageId: eventId, text: eventId },
    })
  writer.turnStarted("busy")
  expect(await write("earlier")).toEqual({ as: "row", uuid: "row-1" })
  expect(await write("earlier")).toEqual({ as: "row", uuid: "row-1" })
  const leaving = write("leaving")
  await until("the append that the conversation's end finds under way", () => f.appends() === 2)
  writer.conversationEnded()
  held.resolve()
  expect(await leaving).toEqual({ as: "row", uuid: "row-2" })
  writer.turnStarted("busy again")
  expect(await write("earlier")).toEqual({ as: "row", uuid: "row-3" })
  expect(await write("leaving")).toEqual({ as: "row", uuid: "row-4" })
})

const before = {
  token: "owned",
  uuid: "row-1",
  door: "prompt",
  submitted: false,
  phase: "before-next",
} as const

function attributing(
  attribute: () => Promise<string | undefined>,
  options: { readonly warned?: string[]; readonly stopping?: boolean } = {},
) {
  return {
    sessionId: "session",
    attribute,
    messageOf: () => "message-1",
    warn: (text: string) => {
      options.warned?.push(text)
    },
    stopping: () => options.stopping === true,
  }
}

test("a row is answered saved only when its message was found and its save finished", async () => {
  delete process.env["LEGION_HOST_RECORDS_PROOF_DIR"]
  const warned: string[] = []
  expect(
    await attributeModRow(
      before,
      attributing(async () => "message-1"),
    ),
  ).toEqual({
    saved: true,
  })
  expect(
    await attributeModRow(
      before,
      attributing(async () => undefined, { warned }),
    ),
  ).toEqual({
    saved: false,
  })
  expect(warned).toEqual([])
  const failing = async (): Promise<never> => {
    throw new Error("no space left")
  }
  expect(await attributeModRow(before, attributing(failing, { warned }))).toEqual({ saved: false })
  expect(warned).toEqual([expect.stringContaining("no space left")])
})

test("the packaged proof holds the row it names, after logging it and until its control file goes", async () => {
  const proof = temporary()
  process.env["LEGION_HOST_RECORDS_PROOF_DIR"] = proof
  const control = join(proof, "control.json")
  const hold = (dispatchMessageId: string): Promise<void> =>
    writeFile(
      control,
      JSON.stringify({ operation: "mod-before-next", action: "hold", dispatchMessageId }),
    )
  const logged = async (): Promise<readonly string[]> =>
    (await readFile(join(proof, "events.jsonl"), "utf8")).trimEnd().split("\n")
  const host = attributing(async () => "message-1")

  await hold("message-2")
  expect(await attributeModRow(before, host)).toEqual({ saved: true, trace: true })
  await hold("message-1")
  expect(await attributeModRow({ ...before, phase: "after-next", wrote: "message" }, host)).toEqual(
    { saved: true, trace: true },
  )
  expect(
    await attributeModRow(
      before,
      attributing(async () => "message-1", { stopping: true }),
    ),
  ).toEqual({ saved: true, trace: true })

  let answered = false
  const held = attributeModRow(before, host).then((answer) => {
    answered = true
    return answer
  })
  await until("the held row's event", async () => (await logged()).length === 4)
  await settled()
  expect(answered).toBe(false)
  await rm(control)
  expect(await held).toEqual({ saved: true, trace: true })
  expect(JSON.parse((await logged())[3] ?? "")).toMatchObject({
    operation: "mod-before-next",
    binding: { sessionId: "session", journalId: "session" },
    uuid: "row-1",
    door: "prompt",
    dispatchMessageId: "message-1",
  })
})

test("the packaged proof holds a note before its write, and again between its row and the save of its UUID", async () => {
  const proof = temporary()
  process.env["LEGION_HOST_RECORDS_PROOF_DIR"] = proof
  const control = join(proof, "control.json")
  const operations = async (): Promise<readonly string[]> =>
    (await readFile(join(proof, "events.jsonl"), "utf8").catch(() => ""))
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => (JSON.parse(line) as { readonly operation: string }).operation)
  let saves = 0
  const host = attributing(async () => {
    saves += 1
    return "message-1"
  })
  const note = { token: "owned", door: "note" } as const

  await writeFile(control, JSON.stringify({ operation: "mod-before-write", action: "hold" }))
  const writing = attributeModRow({ ...note, phase: "before-write" }, host)
  await until("the saved attempt's event", async () => (await operations()).length === 1)
  expect(saves).toBe(1)
  await writeFile(control, JSON.stringify({ operation: "mod-row-written", action: "hold" }))
  expect(await writing).toEqual({ saved: true, trace: true })

  const naming = attributeModRow({ ...note, phase: "after-write", uuid: "row-1" }, host)
  await until("the written row's event", async () => (await operations()).length === 2)
  await settled()
  expect(saves).toBe(1)
  await rm(control)
  expect(await naming).toEqual({ saved: true, trace: true })
  expect(saves).toBe(2)
  expect(await operations()).toEqual(["mod-before-write", "mod-row-written", "mod-after-write"])
})

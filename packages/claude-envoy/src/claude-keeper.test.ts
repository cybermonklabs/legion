import { afterEach, describe, expect, test } from "bun:test"
import { mkdtemp, rm } from "node:fs/promises"
import { createServer, type Server } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import type { RecordPrefixReference, RowReference } from "@legion/envoy-client/host/records"
import { createClaudeKeeper } from "./claude-keeper"

type Fields = Record<string, unknown>

const TRANSCRIPT = "/claude/projects/work/session-a.jsonl"

const READY = {
  kind: "ready",
  sessionId: "session-a",
  generation: "3",
  owner: "opening",
  incarnation: "opening:0",
  transcriptFile: TRANSCRIPT,
  recordsFile: "/claude/envoy-host-records-session-a.ndjson",
}

const LOCATION = {
  kind: "bytes",
  fileId: TRANSCRIPT,
  startByte: 0,
  endByteExclusive: 8,
  digest: "a".repeat(64),
} as const

const ROW: RowReference = {
  binding: { sessionId: "session-a", journalId: "journal-a" },
  journal: { journalId: "journal-a", incarnation: "opening:0" },
  location: LOCATION,
}

const RECORDS: RecordPrefixReference = {
  binding: ROW.binding,
  journal: ROW.journal,
  endByteExclusive: 17,
  digest: "b".repeat(64),
}

const RECEIPT = {
  binding: ROW.binding,
  journal: ROW.journal,
  frontier: LOCATION,
  fence: { kind: "keeper", generation: "3", owner: "opening" },
}

const COMMITTED = {
  kind: "committed",
  generation: "3",
  owner: "opening",
  rows: [ROW],
  receipts: [RECEIPT],
}

const opened: { readonly directory: string; readonly server: Server }[] = []

afterEach(async () => {
  for (const { directory, server } of opened.splice(0)) {
    const closed = Promise.withResolvers<void>()
    server.close(() => closed.resolve())
    await closed.promise
    await rm(directory, { recursive: true, force: true })
  }
})

async function keeperAnswering(answer: (request: Fields) => string) {
  const directory = await mkdtemp(join(tmpdir(), "keeper-"))
  const socketPath = join(directory, "claude.sock")
  const requests: Fields[] = []
  const server = createServer((socket) => {
    let input = ""
    socket.setEncoding("utf8")
    socket.on("data", (part) => {
      input += part
      if (!input.endsWith("\n")) return
      const request = JSON.parse(input)
      requests.push(request)
      socket.end(answer(request))
    })
  })
  const listening = Promise.withResolvers<void>()
  server.once("error", listening.reject)
  server.listen(socketPath, listening.resolve)
  await listening.promise
  opened.push({ directory, server })
  return { keeper: createClaudeKeeper({ sessionId: "session-a", socketPath }), requests }
}

function replying(reply: Fields) {
  return (request: Fields) =>
    `${JSON.stringify({ requestId: request["requestId"], ...(request["operation"] === "capability" ? READY : reply) })}\n`
}

describe("the Claude keeper's save client", () => {
  test("reads the capability with a pending unfenced write", async () => {
    const unfencedWrite = { id: "interval", previousByteLen: 0, currentByteLen: 18 }
    const { keeper } = await keeperAnswering(
      (request) =>
        `${JSON.stringify({ requestId: request["requestId"], ...READY, unfencedWrite })}\n`,
    )
    const capability: unknown = await keeper.capability()
    expect(capability).toEqual({ ...READY, unfencedWrite })
  })

  test("takes the exact requested rows as saved, and sends the fixed save request", async () => {
    const receipts = [{ ...RECEIPT, recordsThrough: RECORDS }]
    const saved = { ...COMMITTED, receipts, recordsThrough: RECORDS }
    const { keeper, requests } = await keeperAnswering(replying(saved))
    const answer: unknown = await keeper.save({ rows: [ROW], recordsThrough: RECORDS })
    expect(answer).toEqual(saved)
    expect(requests[1]).toEqual({
      requestId: expect.any(String),
      sessionId: "session-a",
      rows: [ROW],
      recordsThrough: RECORDS,
    })
  })

  test("takes a save of host records alone, whose reply carries no row", async () => {
    const { keeper } = await keeperAnswering(
      replying({
        kind: "committed",
        generation: "3",
        owner: "opening",
        recordsThrough: RECORDS,
      }),
    )
    expect((await keeper.save({ rows: [], recordsThrough: RECORDS })).kind).toBe("committed")
  })

  test.each([
    ["another owner", { ...COMMITTED, owner: "another" }],
    ["another generation", { ...COMMITTED, generation: "4" }],
    ["no receipt", { ...COMMITTED, receipts: [] }],
    [
      "a receipt of a longer range",
      { ...COMMITTED, receipts: [{ ...RECEIPT, frontier: { ...LOCATION, endByteExclusive: 9 } }] },
    ],
    [
      "another row",
      { ...COMMITTED, rows: [{ ...ROW, location: { ...LOCATION, digest: "c".repeat(64) } }] },
    ],
    ["host records it was not asked for", { ...COMMITTED, recordsThrough: RECORDS }],
  ])("refuses a confirmation naming %s", async (_, reply) => {
    const { keeper } = await keeperAnswering(replying(reply))
    expect((await keeper.save({ rows: [ROW] })).kind).toBe("unavailable")
  })

  test.each([
    ["no answer", () => ""],
    ["half an answer", () => '{"kind":"comm'],
    ["an answer to another request", () => '{"requestId":"other","kind":"committed"}\n'],
  ])("is unavailable on %s", async (_, answer) => {
    const { keeper } = await keeperAnswering(answer)
    expect((await keeper.capability()).kind).toBe("unavailable")
  })

  test("tells a replaced owner from an outage", async () => {
    const reply = { kind: "stale-owner", reason: "another keeper opening owns the session" }
    const { keeper } = await keeperAnswering(replying(reply))
    const answer: unknown = await keeper.save({ rows: [ROW] })
    expect(answer).toEqual(reply)
  })

  test("is unavailable without the launcher's save socket", async () => {
    const keeper = createClaudeKeeper({ sessionId: "session-a", socketPath: "" })
    expect((await keeper.capability()).kind).toBe("unavailable")
    expect((await keeper.save({ rows: [ROW] })).kind).toBe("unavailable")
  })

  test("acknowledges a takeover with the checkpoint it was given", async () => {
    const checkpoint = { sources: [], unfencedWrite: "interval", recordsThrough: RECORDS }
    const { keeper, requests } = await keeperAnswering(
      replying({ kind: "committed", generation: "3", owner: "opening" }),
    )
    expect(await keeper.acknowledgeTakeover(checkpoint)).toEqual({ kind: "committed" })
    expect(requests[0]).toMatchObject({ operation: "acknowledge-takeover", checkpoint })
  })
})

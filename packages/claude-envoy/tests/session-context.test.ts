import { expect, spyOn, test } from "bun:test"
import { mkdir, open, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { sessionContextText } from "../hooks/mod-protocol"
import { createSessionContextWriter, readSessionContextJournal } from "../src/session-context"

const makeDirectory = temporaryDirectories("claude-session-context")
const sessionID = "context-session"
const context = { id: "42", content: "The original message was unavailable. Review entry: round-7." }
const row = (uuid: string, parentUuid: string | null, content: string) => ({
  type: "user", sessionId: sessionID, uuid, parentUuid, isMeta: true,
  message: { role: "user", content: [{ type: "text", text: content }] },
})
const lines = (...rows: unknown[]) => `${rows.map((value) => JSON.stringify(value)).join("\n")}\n`

async function fixture() {
  const configDir = makeDirectory()
  const project = join(configDir, "projects", "-work")
  await mkdir(project, { recursive: true })
  const transcript = join(project, `${sessionID}.jsonl`)
  await writeFile(transcript, lines(row("first", null, "An independent input")))
  return { configDir, transcript }
}

test("context is durable and duplicate-safe across a writer restart without an active delivery", async () => {
  const { configDir, transcript } = await fixture()
  let appends = 0
  const link = {
    request: async (_call: "session.context", args: typeof context) => {
      appends += 1
      const uuid = `context-${appends}`
      await writeFile(transcript, lines(row("first", null, "An independent input"), row(uuid, "first", sessionContextText(args))))
      return { uuid }
    },
  }
  const writer = createSessionContextWriter({ configDir, sessionID, append: (value) => link.request("session.context", value) })
  await Promise.all([writer(context), writer(context)])
  const restarted = createSessionContextWriter({ configDir, sessionID, append: (value) => link.request("session.context", value) })
  await restarted(context)
  expect(appends).toBe(1)
  expect(readSessionContextJournal(await readFile(transcript, "utf8"), sessionID)).toEqual({ contexts: [context], missing: [] })
  await expect(restarted({ ...context, content: "different content under the same id" })).rejects.toThrow("different content")
})

test("a journal write failure rejects and a later retry appends one usable context", async () => {
  const { configDir, transcript } = await fixture()
  let fail = true
  const save = createSessionContextWriter({
    configDir, sessionID,
    append: async (value) => {
      if (fail) throw new Error("journal write refused")
      await writeFile(transcript, lines(row("context", null, sessionContextText(value))))
      return { uuid: "context" }
    },
  })
  await expect(save(context)).rejects.toThrow("journal write refused")
  expect(readSessionContextJournal(await readFile(transcript, "utf8"), sessionID).contexts).toEqual([])
  fail = false
  await save(context)
  expect(readSessionContextJournal(await readFile(transcript, "utf8"), sessionID).contexts).toEqual([context])
})

test("an append answer without its durable transcript row is not a saved context", async () => {
  const { configDir } = await fixture()
  const save = createSessionContextWriter({ configDir, sessionID, append: async () => ({ uuid: "not-written" }) })
  await expect(save(context)).rejects.toThrow("transcript")
})

test("a failed fsync rejects even after append, and retry syncs the same row without another append", async () => {
  const { configDir, transcript } = await fixture()
  let appends = 0
  const save = createSessionContextWriter({
    configDir, sessionID,
    append: async (value) => {
      appends += 1
      await writeFile(transcript, lines(row("context", null, sessionContextText(value))))
      return { uuid: "context" }
    },
  })
  const file = await open(transcript, "r+")
  const sync = spyOn(Object.getPrototypeOf(file), "sync").mockRejectedValue(new Error("fsync refused"))
  try {
    await expect(save(context)).rejects.toThrow("fsync refused")
    expect(appends).toBe(1)
  } finally {
    sync.mockRestore()
    await file.close()
  }
  await save(context)
  expect(appends).toBe(1)
})

test("prompt recovery restores only journaled context missing from the active branch", () => {
  const journal = lines(
    row("first", null, "independent input"),
    row("context", "first", sessionContextText(context)),
    row("old-answer", "context", "old answer"),
    row("recovered-input", "first", "recovered prompt"),
  )
  expect(readSessionContextJournal(journal, sessionID)).toEqual({ contexts: [context], missing: [context] })
  const restored = `${journal}${lines(row("restored", "recovered-input", sessionContextText(context)))}`
  expect(readSessionContextJournal(restored, sessionID)).toEqual({ contexts: [context], missing: [] })
  const compacted = `${restored}${lines({ type: "system", subtype: "compact_boundary", sessionId: sessionID, uuid: "compact", parentUuid: "restored", logicalParentUuid: "restored" }, row("summary", "compact", "summary omitted context"))}`
  expect(readSessionContextJournal(compacted, sessionID)).toEqual({ contexts: [context], missing: [context] })
})

test("context journals isolate sessions and refuse damaged complete records", () => {
  expect(readSessionContextJournal(lines({ ...row("foreign", null, sessionContextText(context)), sessionId: "another-session" }), sessionID)).toEqual({ contexts: [], missing: [] })
  expect(() => readSessionContextJournal(`${lines(row("context", null, sessionContextText(context)))}not-json\n`, sessionID)).toThrow()
})

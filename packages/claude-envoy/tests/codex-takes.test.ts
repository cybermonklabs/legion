import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { appendFile, readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { fitArgument } from "../src/codex/codex-cli"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { codexInboxDirectory, putInbox, takeInbox } from "../src/codex/codex-inbox"
import { codexTakes } from "../src/codex/codex-takes"
import { followTranscript, transcriptEvents } from "../src/codex/codex-transcript"
import {
  queuedTakesDirectory,
  readTakenMessages,
  takenMarkerName,
  takenMessagesDirectory,
} from "../src/taken-messages"
import { waitFor } from "./channel-session-harness"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-takes")

function userLine(id: string, text: string): string {
  return JSON.stringify({
    // All rows deliberately share one timestamp: correlation must use journal order instead.
    timestamp: "2026-12-09T00:00:00.000Z",
    type: "event_msg",
    payload: {
      type: "item_completed",
      item: { type: "UserMessage", id, content: [{ type: "text", text }] },
    },
  })
}

function user(id: string, text: string) {
  return transcriptEvents(userLine(id, text))
}

test("queue receipts stay absent; each transcript user event restores exactly one identical message, including after restart", async () => {
  const directory = scratch()
  const warnings: string[] = []
  const before = codexTakes(directory, (text) => warnings.push(text))
  before.expect("thread", "identical body", { sessionId: "recipient", messageId: "first" }, 10)
  before.expect("thread", "identical body", { sessionId: "recipient", messageId: "second" }, 10)
  for (const event of user("historical-identical", "identical body"))
    before.observe("thread", event, 0)
  expect(await readTakenMessages(directory, "recipient")).toEqual(new Set())
  const firstEvent = user("user-1", "identical body")
  for (const event of firstEvent) before.observe("thread", event, 10)
  await waitFor(
    async () => (await readTakenMessages(directory, "recipient")).has("first"),
    "the first transcript take",
  )
  expect(await readTakenMessages(directory, "recipient")).toEqual(new Set(["first"]))
  // Model a crash after the journal take but before its marker survived.
  await rm(join(takenMessagesDirectory(directory, "recipient"), takenMarkerName("first")))
  const after = codexTakes(directory, (text) => warnings.push(text))
  await after.restore("thread")
  // Loading pending attribution itself is no take. Replaying the first event must not take second.
  expect(await readTakenMessages(directory, "recipient")).toEqual(new Set())
  for (const event of user("historical-identical", "identical body"))
    after.observe("thread", event, 0)
  for (const event of firstEvent) after.observe("thread", event, 10)
  for (const event of firstEvent) after.observe("thread", event, 10)
  await waitFor(
    async () => (await readTakenMessages(directory, "recipient")).has("first"),
    "the reconciled first take after restart",
  )
  await after.restore("thread")
  expect(await readTakenMessages(directory, "recipient")).toEqual(new Set(["first"]))
  for (const event of user("user-2", "identical body")) after.observe("thread", event, 20)
  await waitFor(
    async () => (await readTakenMessages(directory, "recipient")).has("second"),
    "the second transcript take",
  )
  expect(warnings).toEqual([])
})

test("a fitted long queue matches its real transcript argument and keeps the original recipient across /new", async () => {
  const directory = scratch()
  const takes = codexTakes(directory, (warning) => {
    throw new Error(warning)
  })
  const original = "long message ".repeat(10_000)
  const fitted = fitArgument(original, join(directory, "long"))
  expect(fitted).not.toBe(original)
  takes.expect(
    "thread-after-new",
    fitted,
    { sessionId: "original-recipient", messageId: "long" },
    0,
  )
  for (const event of user("wrong-thread", fitted)) takes.observe("thread-before-new", event, 0)
  for (const event of user("unfitted", original)) takes.observe("thread-after-new", event, 0)
  expect(await readTakenMessages(directory, "original-recipient")).toEqual(new Set())
  const restored = codexTakes(directory, (warning) => {
    throw new Error(warning)
  })
  await restored.restore("thread-after-new")
  expect(await readTakenMessages(directory, "original-recipient")).toEqual(new Set())
  for (const event of user("actual-fitted-row", fitted))
    restored.observe("thread-after-new", event, 0)
  await waitFor(
    async () => (await readTakenMessages(directory, "original-recipient")).has("long"),
    "the fitted queue take",
  )
  expect(await readTakenMessages(directory, "thread-after-new")).toEqual(new Set())
})

test("a failed queue cannot turn a later identical user row into a take", async () => {
  const directory = scratch()
  const binary = join(directory, "codex")
  const journal = join(directory, "rollout.jsonl")
  await writeFile(binary, `#!${process.execPath}\nprocess.exit(1)\n`, { mode: 0o700 })
  await writeFile(journal, "")
  const takes = codexTakes(directory, (warning) => {
    throw new Error(warning)
  })
  await expect(
    takes.queue(
      { executable: binary, codexHome: directory, env: {} },
      "thread",
      { content: "failed queue", take: { sessionId: "recipient", messageId: "failed" } },
      journal,
    ),
  ).rejects.toThrow("queue exited 1")
  const afterRestart = codexTakes(directory, (warning) => {
    throw new Error(warning)
  })
  await afterRestart.restore("thread")
  for (const event of user("typed-later", "failed queue")) afterRestart.observe("thread", event, 0)
  expect(await readTakenMessages(directory, "recipient")).toEqual(new Set())
})

test("the inbox's taken rename is not take evidence", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, "thread")
  await putInbox(inbox, { content: "card", take: { sessionId: "recipient", messageId: "card" } })
  expect(await takeInbox(inbox, "hook")).toHaveLength(1)
  expect(await readTakenMessages(directory, "recipient")).toEqual(new Set())
})

for (const [flush, person] of [
  ["success", false],
  ["success", true],
  ["success", "legacy"],
  ["failure", false],
] as const) {
  test(`PostToolUse ${person === "legacy" ? "legacy person turn" : person ? "person turn" : "card"} records only after stdout flush ${flush}`, async () => {
    const directory = scratch()
    const inbox = codexInboxDirectory(directory, "thread")
    const recipient = person === "legacy" ? "thread" : "original-recipient"
    await putInbox(inbox, {
      content: "card text",
      ...(person === "legacy" ? {} : { take: { sessionId: recipient, messageId: "card" } }),
      ...(person ? { dispatchMessageId: "card" } : {}),
    })
    const ready = join(directory, "write-started")
    const release = join(directory, "release-write")
    const preload = join(directory, "hold-stdout.ts")
    // A real hook process is held at its stdout write, not at a delivery callback. The original
    // Bun.write still writes its real pipe on success; failure models the pipe refusing a write.
    await writeFile(
      preload,
      `
import {existsSync, writeFileSync} from 'node:fs';
const original = Bun.write;
Bun.write = async (destination, value, ...rest) => {
  writeFileSync(${JSON.stringify(ready)}, '');
  // Another process owns this gate, so a fake clock cannot advance it.
  while (!existsSync(${JSON.stringify(release)})) await Bun.sleep(1);
  ${flush === "failure" ? "throw new Error('stdout flush failed');" : "return original(destination, value, ...rest);"}
};
`,
    )
    const child = Bun.spawn(
      [
        process.execPath,
        "--preload",
        preload,
        join(import.meta.dir, "../hooks/codex-tool-hook.ts"),
      ],
      {
        env: { PATH: process.env["PATH"] ?? "", PLUGIN_DATA: directory, ...NO_TRANSPILER_CACHE },
        stdin: new TextEncoder().encode(JSON.stringify({ session_id: "thread" })),
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    const output = new Response(child.stdout).text()
    const errors = new Response(child.stderr).text()
    try {
      await waitFor(async () => existsSync(ready), "the hook reaching stdout flush")
      expect(await readTakenMessages(directory, recipient)).toEqual(new Set())
      await writeFile(release, "")
      expect(await child.exited).toBe(0)
      if (flush === "success") {
        const printed = JSON.parse(await output)
        expect(printed.hookSpecificOutput.additionalContext).toContain("card text")
        expect(await readTakenMessages(directory, recipient)).toEqual(new Set(["card"]))
      } else {
        expect(await output).toBe("")
        expect(await errors).toContain("stdout flush failed")
        expect(await readTakenMessages(directory, recipient)).toEqual(new Set())
      }
    } finally {
      child.kill()
      await child.exited
      await output
      await errors
    }
  }, 60_000)
}

for (const path of ["idle", "turn-end-sweep"] as const) {
  test(`${path} stores queue attribution before spawn and records no take until a transcript user event`, async () => {
    const directory = scratch()
    const queued = join(directory, "queue-observed.json")
    const binary = join(directory, "codex")
    const journal = join(directory, "rollout.jsonl")
    const content = path === "idle" ? "long queue message ".repeat(10_000) : "actual queue body"
    // A prior row with identical words and timestamp is not this delivery. Non-ASCII text
    // before it also checks that follower positions count bytes, not JavaScript characters.
    await writeFile(journal, `${userLine("unicode", "é漢")}\n${userLine("historical", content)}\n`)
    await writeFile(
      binary,
      `#!${process.execPath}
import { readdirSync, writeFileSync } from 'node:fs';
const argument = process.argv.find((word) => word.startsWith('--message=')).slice('--message='.length);
const pending = readdirSync(${JSON.stringify(queuedTakesDirectory(directory, "thread"))});
writeFileSync(${JSON.stringify(queued)}, JSON.stringify({argument, pending}));
`,
      { mode: 0o700 },
    )
    const takes = codexTakes(directory, (warning) => {
      throw new Error(warning)
    })
    const follower = followTranscript(journal, (line, byteStart) => {
      for (const event of transcriptEvents(line)) takes.observe("thread", event, byteStart)
    })
    const inbox = codexInboxDirectory(directory, "thread")
    const delivery = createCodexDelivery({
      inboxDirectory: () => inbox,
      sessionId: () => "thread",
      queue: (item) =>
        takes.queue({ executable: binary, codexHome: directory, env: {} }, "thread", item, journal),
      warn: (warning) => {
        throw new Error(warning)
      },
    })
    try {
      if (path === "turn-end-sweep") delivery.turnStarted()
      const written = delivery.deliver({
        content,
        dispatchMessageId: "message",
        take: { sessionId: "recipient", messageId: "message" },
      })
      if (path === "turn-end-sweep") {
        await waitFor(
          async () => existsSync(join(inbox, "waiting")),
          "the line entering the running-turn inbox",
        )
        await delivery.turnEnded()
      }
      await written
      const observed = JSON.parse(await readFile(queued, "utf8"))
      expect(observed.pending).toHaveLength(1)
      expect(observed.argument).toEqual(
        path === "idle" ? expect.stringContaining("the whole of it is in") : content,
      )
      expect(await readTakenMessages(directory, "recipient")).toEqual(new Set())
      await appendFile(journal, `${userLine("queue-user-row", observed.argument)}\n`)
      await waitFor(
        async () => (await readTakenMessages(directory, "recipient")).has("message"),
        "the queued input entering the transcript",
      )
    } finally {
      follower.stop()
      await delivery.stop()
    }
  }, 60_000)
}

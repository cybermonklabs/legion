import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { appendFile, readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { CodexCommand } from "../src/codex/codex-cli"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { codexInboxDirectory, putInbox, takeInbox } from "../src/codex/codex-inbox"
import { dispatchPrompt } from "../src/codex/codex-message-id"
import { codexTakes } from "../src/codex/codex-takes"
import { followTranscript, transcriptEvents } from "../src/codex/codex-transcript"
import {
  queuedTakesDirectory,
  takenMarkerName,
  takenMessagesDirectory,
} from "../src/taken-messages"
import { codexHostExecutable } from "./codex-server-process"
import { recordedTakes } from "./recorded-takes"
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

/** A stand-in `codex` in `directory` that answers `codex queue` as Codex does once it has stored
 *  the message, which writes no transcript row, and keeps the `--message=` argument it was handed,
 *  which `argument` reads back. */
async function storingCodex(
  directory: string,
): Promise<{ readonly command: CodexCommand; readonly argument: () => Promise<string> }> {
  const binary = join(directory, "codex")
  const kept = join(directory, "queued-argument")
  await writeFile(
    binary,
    `#!${process.execPath}
import { writeFileSync } from 'node:fs';
const word = process.argv.find((each) => each.startsWith('--message='));
writeFileSync(${JSON.stringify(kept)}, word.slice('--message='.length));
`,
    { mode: 0o700 },
  )
  return {
    command: { executable: binary, codexHome: directory, env: {} },
    argument: () => readFile(kept, "utf8"),
  }
}

test("queue receipts stay absent; each transcript user event restores exactly one identical message, including after restart", async () => {
  const directory = scratch()
  const warnings: string[] = []
  // Ten bytes of transcript before the queue: a row that can take a queued message starts at
  // byte 10 or after.
  const journal = join(directory, "rollout.jsonl")
  await writeFile(journal, "0123456789")
  const { command } = await storingCodex(directory)
  const before = codexTakes(directory, (text) => warnings.push(text))
  for (const messageId of ["first", "second"]) {
    await before.queue(
      command,
      "thread",
      { content: "identical body", take: { sessionId: "recipient", messageId } },
      journal,
    )
  }
  for (const event of user("historical-identical", "identical body"))
    before.observe("thread", event, 0)
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
  const firstEvent = user("user-1", "identical body")
  for (const event of firstEvent) before.observe("thread", event, 10)
  await until("the first transcript take", async () =>
    (await recordedTakes(directory, "recipient")).has("first"),
  )
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
  // Model a crash after the journal take but before its marker survived.
  await rm(join(takenMessagesDirectory(directory, "recipient"), takenMarkerName("first")))
  const after = codexTakes(directory, (text) => warnings.push(text))
  await after.restore("thread")
  // Loading pending attribution itself is no take. Replaying the first event must not take second.
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
  for (const event of user("historical-identical", "identical body"))
    after.observe("thread", event, 0)
  for (const event of firstEvent) after.observe("thread", event, 10)
  for (const event of firstEvent) after.observe("thread", event, 10)
  await until("the reconciled first take after restart", async () =>
    (await recordedTakes(directory, "recipient")).has("first"),
  )
  await after.restore("thread")
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
  for (const event of user("user-2", "identical body")) after.observe("thread", event, 20)
  await until("the second transcript take", async () =>
    (await recordedTakes(directory, "recipient")).has("second"),
  )
  expect(warnings).toEqual([])
})

test("a fitted long queue matches its real transcript argument and keeps the original recipient across /new", async () => {
  const directory = scratch()
  const takes = codexTakes(directory, (warning) => {
    throw new Error(warning)
  })
  const journal = join(directory, "rollout.jsonl")
  await writeFile(journal, "")
  const { command, argument } = await storingCodex(directory)
  const original = "long message ".repeat(10_000)
  await takes.queue(
    command,
    "thread-after-new",
    { content: original, take: { sessionId: "original-recipient", messageId: "long" } },
    journal,
  )
  const fitted = await argument()
  expect(fitted).not.toBe(original)
  expect(fitted).toContain("the whole of it is in")
  for (const event of user("wrong-thread", fitted)) takes.observe("thread-before-new", event, 0)
  for (const event of user("unfitted", original)) takes.observe("thread-after-new", event, 0)
  expect(await recordedTakes(directory, "original-recipient")).toEqual(new Set())
  const restored = codexTakes(directory, (warning) => {
    throw new Error(warning)
  })
  await restored.restore("thread-after-new")
  expect(await recordedTakes(directory, "original-recipient")).toEqual(new Set())
  for (const event of user("actual-fitted-row", fitted))
    restored.observe("thread-after-new", event, 0)
  await until("the fitted queue take", async () =>
    (await recordedTakes(directory, "original-recipient")).has("long"),
  )
  expect(await recordedTakes(directory, "thread-after-new")).toEqual(new Set())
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
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
})

test("the inbox's taken rename is not take evidence", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, "thread")
  await putInbox(inbox, { content: "card", take: { sessionId: "recipient", messageId: "card" } })
  expect(await takeInbox(inbox, "hook")).toHaveLength(1)
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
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
    // Codex hands PostToolUse the session's transcript, which a person turn's admission claim
    // reads for the Send's native row.
    const transcript = join(directory, "rollout.jsonl")
    await writeFile(transcript, "")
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
    // Codex runs the hook as its own child, and a person turn's admission claim names that
    // `codex` process (`hookHost`): a shell named `codex` runs it here.
    const child = Bun.spawn(
      [
        codexHostExecutable(join(directory, "host")),
        "-c",
        '"$1" --preload "$2" "$3"',
        "codex",
        process.execPath,
        preload,
        join(import.meta.dir, "../hooks/codex-tool-hook.ts"),
      ],
      {
        env: { PATH: process.env["PATH"] ?? "", PLUGIN_DATA: directory, ...NO_TRANSPILER_CACHE },
        stdin: new TextEncoder().encode(
          JSON.stringify({ session_id: "thread", transcript_path: transcript }),
        ),
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    const output = new Response(child.stdout).text()
    const errors = new Response(child.stderr).text()
    try {
      await until("the hook reaching stdout flush", () => existsSync(ready))
      expect(await recordedTakes(directory, recipient)).toEqual(new Set())
      await writeFile(release, "")
      expect(await child.exited).toBe(0)
      if (flush === "success") {
        const printed = JSON.parse(await output)
        expect(printed.hookSpecificOutput.additionalContext).toContain("card text")
        expect(await recordedTakes(directory, recipient)).toEqual(new Set(["card"]))
      } else {
        expect(await output).toBe("")
        expect(await errors).toContain("stdout flush failed")
        expect(await recordedTakes(directory, recipient)).toEqual(new Set())
      }
    } finally {
      // The hook is the shell's child: let it past its held write before the shell is killed,
      // so neither keeps the pipes open.
      await writeFile(release, "")
      child.kill()
      await child.exited
      await output
      await errors
    }
  })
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
      nativeRow: async () => false,
      hookTake: () => undefined,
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
        await until("the line entering the running-turn inbox", () =>
          existsSync(join(inbox, "waiting")),
        )
        await delivery.turnEnded()
      }
      await written
      const observed = JSON.parse(await readFile(queued, "utf8"))
      expect(observed.pending).toHaveLength(1)
      // A person's message is queued framed with its Dispatch marker (`queuedPrompt`), the text
      // the admission hook reads.
      expect(observed.argument).toEqual(
        path === "idle"
          ? expect.stringContaining("the whole of it is in")
          : dispatchPrompt("message", content),
      )
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
      await appendFile(journal, `${userLine("queue-user-row", observed.argument)}\n`)
      await until("the queued input entering the transcript", async () =>
        (await recordedTakes(directory, "recipient")).has("message"),
      )
    } finally {
      follower.stop()
      await delivery.stop()
    }
  })
}

import { describe, expect, onTestFinished, spyOn, test } from "bun:test"
import { existsSync, mkdtempSync, readdirSync, readFileSync } from "node:fs"
import { createHash } from "node:crypto"
import { appendFile, readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { CodexLaunch } from "@legion/envoy-client/codex-dispatch"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { CodexCommand } from "../src/codex/codex-cli"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { followRollout } from "../src/codex/codex-history"
import { codexInboxDirectory, putInbox, takeInbox, uuidV7Time } from "../src/codex/codex-inbox"
import { type CodexTakes, codexTakes } from "../src/codex/codex-takes"
import { takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import type { TranscriptFollower } from "../src/transcript-follower"
import { codexFixtureCommand, FIXTURE_CODEX_THREAD } from "./codex-launch-fixture"
import { recordedTakes } from "./recorded-takes"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-takes")

function rootHookInput(directory: string): Uint8Array {
  return new TextEncoder().encode(
    JSON.stringify({
      session_id: FIXTURE_CODEX_THREAD,
      transcript_path: join(
        directory,
        "sessions",
        `rollout-2026-01-02T03-04-05-${FIXTURE_CODEX_THREAD}.jsonl`,
      ),
    }),
  )
}

function userLine(id: string, text: string, clientId?: string): string {
  return `${JSON.stringify({
    timestamp: "2026-12-09T00:00:00.000Z",
    type: "event_msg",
    payload: {
      type: "item_completed",
      item: {
        type: "UserMessage",
        id,
        ...(clientId === undefined ? {} : { client_id: clientId }),
        content: [{ type: "text", text }],
      },
    },
  })}\n`
}

const TYPED = "8b73ada1-99dd-4315-9f41-a8da79cae2a5"

function storingCodex(directory: string, status = 204, sentDirectory?: string) {
  const launch = {
    pid: 2,
    start: "1",
    device: "1",
    inode: "1",
    marker: crypto.randomUUID(),
    directory: mkdtempSync(join(directory, "relay-")),
  } satisfies CodexLaunch
  const runs: { argument: string; clientId: string; records?: unknown[] }[] = []
  const relay = Bun.serve({
    unix: join(launch.directory, "relay.sock"),
    async fetch(request) {
      const body = (await request.json()) as { text: string; messageId: string }
      const records =
        sentDirectory === undefined
          ? undefined
          : readdirSync(sentDirectory).map((name) => ({
              name,
              ...JSON.parse(readFileSync(join(sentDirectory, name), "utf8")),
            }))
      runs.push({
        argument: body.text,
        clientId: body.messageId,
        ...(records === undefined ? {} : { records }),
      })
      return new Response(status === 204 ? null : "queue reply failed", { status })
    },
  })
  onTestFinished(() => relay.stop(true))
  return { launch, runs }
}

function appServer(atAdd: string): string {
  return `#!${process.execPath}
import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
let buffer = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  buffer += chunk;
  for (let at = buffer.indexOf("\\n"); at >= 0; at = buffer.indexOf("\\n")) {
    const message = JSON.parse(buffer.slice(0, at));
    buffer = buffer.slice(at + 1);
    if (message.id === undefined) continue;
    if (message.method === "thread/queue/add") {
      const argument = message.params.input[0].text;
      const clientId = message.params.clientUserMessageId;
      ${atAdd}
    }
    process.stdout.write(JSON.stringify({ id: message.id, result: {} }) + "\\n");
  }
});
`
}

async function storingAppServer(
  directory: string,
  exitCode?: number,
): Promise<{
  readonly command: CodexCommand
  readonly run: () => Promise<{ readonly argument: string; readonly clientId: string }>
}> {
  const binary = join(directory, exitCode === undefined ? "codex" : `codex-exit-${exitCode}`)
  const kept = join(directory, "queued-run.json")
  const exit = exitCode === undefined ? "" : ` process.exit(${exitCode});`
  await writeFile(
    binary,
    appServer(
      `writeFileSync(${JSON.stringify(kept)}, JSON.stringify({ argument, clientId }));${exit}`,
    ),
    { mode: 0o700 },
  )
  return {
    command: { executable: binary, codexHome: directory, env: {} },
    run: async () => JSON.parse(await readFile(kept, "utf8")),
  }
}

function follow(
  directory: string,
  thread: string,
  path: string,
  takes: CodexTakes,
): TranscriptFollower {
  return followRollout({
    onEvent: (event) => takes.observe(event),
    path,
    sessionId: thread,
    stateDirectory: directory,
    stream: undefined,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
}

function refuseWarnings(warning: string): never {
  throw new Error(warning)
}

test("a queue's return is no take: each line put in with thread/queue/add is named by its very client id, among identical words, and a restart's read of the rollout takes it again", async () => {
  const directory = scratch()
  const journal = join(directory, "rollout.jsonl")
  await writeFile(journal, "")
  const codex = storingCodex(directory)
  const takes = codexTakes(directory, refuseWarnings)
  const beforeQueue = Date.now()
  const clock = spyOn(Date, "now").mockReturnValue(beforeQueue)
  try {
    for (const messageId of ["first", "second"]) {
      await takes.queueInLaunch(
        codex.launch,
        "thread",
        { content: "identical body", take: { sessionId: "recipient", messageId } },
        journal,
      )
    }
  } finally {
    clock.mockRestore()
  }
  const [first, second] = codex.runs
  if (first === undefined || second === undefined) throw new Error("a queue run kept nothing")
  expect(uuidV7Time(first.clientId)).toBeDefined()
  expect(uuidV7Time(second.clientId)).toBeDefined()
  expect(first.clientId).not.toBe(second.clientId)
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
  let follower = follow(directory, "thread", journal, takes)
  try {
    await appendFile(journal, userLine("typed", "identical body", TYPED))
    const handRun = `${first.clientId.slice(0, 15)}000-8000-000000000000`
    await appendFile(journal, userLine("hand-run", first.argument, handRun))
    await follower.read()
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
    await appendFile(journal, userLine("first-row", first.argument, first.clientId))
    await follower.read()
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
  } finally {
    follower.stop()
  }
  await rm(join(takenMessagesDirectory(directory, "recipient"), takenMarkerName("first")))
  follower = follow(directory, "thread", journal, codexTakes(directory, refuseWarnings))
  try {
    await follower.read()
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
    await appendFile(journal, userLine("second-row", second.argument, second.clientId))
    await follower.read()
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first", "second"]))
  } finally {
    follower.stop()
  }
})

test("a queue that failed after Codex stored its line keeps its row's take apart from the next queue of the same words", async () => {
  const directory = scratch()
  const journal = join(directory, "rollout.jsonl")
  await writeFile(journal, "")
  const failing = storingCodex(directory, 503)
  const codex = storingCodex(directory)
  const takes = codexTakes(directory, refuseWarnings)
  const item = (messageId: string) => ({
    content: "identical body",
    take: { sessionId: "recipient", messageId },
  })
  await expect(takes.queueInLaunch(failing.launch, "thread", item("first"), journal)).rejects.toThrow(
    "queue reply failed",
  )
  await takes.queueInLaunch(codex.launch, "thread", item("second"), journal)
  const [first] = failing.runs
  const [second] = codex.runs
  if (first === undefined || second === undefined) throw new Error("a queue run kept nothing")
  const follower = follow(directory, "thread", journal, takes)
  try {
    await appendFile(journal, userLine("first-row", first.argument, first.clientId))
    await follower.read()
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
    await appendFile(journal, userLine("second-row", second.argument, second.clientId))
    await follower.read()
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first", "second"]))
  } finally {
    follower.stop()
  }
})

test("a fitted long queue's row takes the message of the recipient it was sent for, across /new, and the line in another thread's rollout takes nothing", async () => {
  const directory = scratch()
  const codex = storingCodex(directory)
  const takes = codexTakes(directory, refuseWarnings)
  const beforeNew = join(directory, "rollout-before-new.jsonl")
  const afterNew = join(directory, "rollout-after-new.jsonl")
  await writeFile(beforeNew, "")
  await writeFile(afterNew, "")
  const original = "long message ".repeat(10_000)
  await takes.queueInLaunch(
    codex.launch,
    "thread-after-new",
    { content: original, take: { sessionId: "original-recipient", messageId: "long" } },
    afterNew,
  )
  const [run] = codex.runs
  if (run === undefined) throw new Error("the long input did not reach the relay")
  const { argument, clientId } = run
  expect(argument).not.toBe(original)
  expect(argument).toContain("the whole of it is in")
  const followers = [
    follow(directory, "thread-before-new", beforeNew, takes),
    follow(directory, "thread-after-new", afterNew, takes),
  ]
  try {
    await appendFile(beforeNew, userLine("wrong-thread", argument, clientId))
    for (const follower of followers) await follower.read()
    expect(await recordedTakes(directory, "original-recipient")).toEqual(new Set())
    await appendFile(afterNew, userLine("actual-fitted-row", argument, clientId))
    for (const follower of followers) await follower.read()
    expect(await recordedTakes(directory, "original-recipient")).toEqual(new Set(["long"]))
    expect(await recordedTakes(directory, "thread-after-new")).toEqual(new Set())
  } finally {
    for (const follower of followers) follower.stop()
  }
})

test("a failed queue's words typed later take nothing", async () => {
  const directory = scratch()
  const { launch } = storingCodex(directory, 503)
  const journal = join(directory, "rollout.jsonl")
  await writeFile(journal, "")
  const takes = codexTakes(directory, refuseWarnings)
  await expect(
    takes.queueInLaunch(
      launch,
      "thread",
      { content: "failed queue", take: { sessionId: "recipient", messageId: "failed" } },
      journal,
    ),
  ).rejects.toThrow("queue reply failed")
  const follower = follow(directory, "thread", journal, takes)
  try {
    await appendFile(journal, userLine("typed-later", "failed queue", TYPED))
    await follower.read()
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
  } finally {
    follower.stop()
  }
})

// If this test fails because it is brittle, delete it.
test("a queue with no transcript says that no take can be recorded", async () => {
  const directory = scratch()
  const codex = storingCodex(directory)
  const warnings: string[] = []
  await codexTakes(directory, (warning) => warnings.push(warning)).queueInLaunch(
    codex.launch,
    "thread",
    { content: "ephemeral", take: { sessionId: "recipient", messageId: "ephemeral" } },
    null,
  )
  expect(warnings).toEqual(["the Codex queue has no transcript path; no take can be recorded"])
})

test("the inbox's taken rename is not take evidence", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, "thread")
  await putInbox(inbox, { content: "card", take: { sessionId: "recipient", messageId: "card" } })
  expect(await takeInbox(inbox, "hook")).toHaveLength(1)
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
})

test("PostToolUse under plain Codex leaves a staged Dispatch message waiting", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, FIXTURE_CODEX_THREAD)
  const name = await putInbox(inbox, {
    content: "staged Dispatch message",
    take: { sessionId: FIXTURE_CODEX_THREAD, messageId: "staged" },
  })
  const child = Bun.spawn(
    [process.execPath, join(import.meta.dir, "../hooks/codex-tool-hook.ts")],
    {
      env: { HOME: directory, PATH: process.env["PATH"] ?? "", PLUGIN_DATA: directory },
      stdin: rootHookInput(directory),
      stdout: "pipe",
    },
  )
  const [exit, output] = await Promise.all([child.exited, new Response(child.stdout).text()])
  expect(exit).toBe(0)
  expect(output).toBe("")
  expect(existsSync(join(inbox, "waiting", name))).toBe(true)
  expect(await recordedTakes(directory, FIXTURE_CODEX_THREAD)).toEqual(new Set())
})

for (const [flush, person] of [
  ["success", false],
  ["success", true],
  ["success", "legacy"],
  ["failure", false],
] as const) {
  test(`PostToolUse ${person === "legacy" ? "legacy person turn" : person ? "person turn" : "card"} records only after stdout flush ${flush}`, async () => {
    const directory = scratch()
    const inbox = codexInboxDirectory(directory, FIXTURE_CODEX_THREAD)
    const recipient = person === "legacy" ? FIXTURE_CODEX_THREAD : "original-recipient"
    await putInbox(inbox, {
      content: "card text",
      ...(person === "legacy" ? {} : { take: { sessionId: recipient, messageId: "card" } }),
      ...(person ? { dispatchMessageId: "card" } : {}),
    })
    const ready = join(directory, "write-started")
    const release = join(directory, "release-write")
    const preload = join(directory, "hold-stdout.ts")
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
    const launch = codexFixtureCommand(
      directory,
      [
        process.execPath,
        "--preload",
        preload,
        join(import.meta.dir, "../hooks/codex-tool-hook.ts"),
      ],
      {
        HOME: directory,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: directory,
        ...NO_TRANSPILER_CACHE,
      },
    )
    const child = Bun.spawn([launch.command, ...launch.args], {
      env: launch.env,
      stdin: rootHookInput(directory),
      stdout: "pipe",
      stderr: "pipe",
    })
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
      child.kill()
      await child.exited
      await output
      await errors
    }
  })
}

for (const path of ["idle", "turn-end-sweep"] as const) {
  for (const kind of ["person's Send", "card"] as const) {
    test(`${path} keeps a ${kind}'s take under its line's client id before the queue, and records it only at the row of that id`, async () => {
      const directory = scratch()
      const journal = join(directory, "rollout.jsonl")
      const inbox = codexInboxDirectory(directory, "thread")
      const take = { sessionId: "recipient", messageId: "message" }
      const content = path === "idle" ? "long queue message ".repeat(10_000) : "actual queue body"
      await writeFile(journal, userLine("historical", content))
      const relay = storingCodex(directory, 204, join(inbox, "sent"))
      const takes = codexTakes(directory, refuseWarnings)
      const follower = follow(directory, "thread", journal, takes)
      const delivery = createCodexDelivery({
        inboxDirectory: () => inbox,
        sessionId: () => "thread",
        queue: (item) => takes.queueInLaunch(relay.launch, "thread", item, journal),
        warn: refuseWarnings,
      })
      try {
        if (path === "turn-end-sweep") delivery.turnStarted()
        const written = delivery.deliver({
          content,
          ...(kind === "card" ? { eventId: "event" } : { dispatchMessageId: "message" }),
          take,
        })
        if (path === "turn-end-sweep") {
          await until("the line entering the running-turn inbox", () =>
            existsSync(join(inbox, "waiting")),
          )
          await delivery.turnEnded()
        }
        await written
        const [run] = relay.runs
        if (run === undefined) throw new Error("the delivery did not reach the relay")
        expect(run.argument).toEqual(
          path === "idle" ? expect.stringContaining("the whole of it is in") : content,
        )
        expect(run.records).toEqual([
          {
            name: `${run.clientId}.json`,
            digest: createHash("sha256").update(run.argument).digest("hex"),
            ...(path === "idle" ? { cut: true } : {}),
            ...(kind === "card" ? { eventId: "event" } : { dispatchMessageId: "message" }),
            take,
          },
        ])
        await follower.read()
        expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
        await appendFile(journal, userLine("queue-user-row", run.argument, run.clientId))
        await until("the queued input entering the transcript", async () =>
          (await recordedTakes(directory, "recipient")).has("message"),
        )
      } finally {
        follower.stop()
        await delivery.stop()
      }
    })
  }
}

function legacyQueueCommand(executable: string, codexHome: string): CodexCommand {
  return {
    executable,
    codexHome,
    env: { LEGION_CODEX_QUEUE_REMOTE: `unix://${join(codexHome, "codex.sock")}` },
  }
}

const STAND_IN_RUN = `
const time = Date.now().toString(16).padStart(12, '0');
const clientId = time.slice(0, 8) + '-' + time.slice(8) + '-7d5e-9a41-6c0e3b2f8a17';
const argument = process.argv.find((word) => word.startsWith('--message=')).slice('--message='.length);
`

async function storingCodexCli(
  directory: string,
  exitCode = 0,
): Promise<{
  readonly command: CodexCommand
  readonly run: () => Promise<{ readonly argument: string; readonly clientId: string }>
  readonly latestClientId: () => string | undefined
}> {
  const binary = join(directory, exitCode === 0 ? "codex" : `codex-exit-${exitCode}`)
  const kept = join(directory, "queued-run.json")
  await writeFile(
    binary,
    `#!${process.execPath}
import { renameSync, writeFileSync } from 'node:fs';
${STAND_IN_RUN}
writeFileSync(${JSON.stringify(`${kept}.tmp`)}, JSON.stringify({ argument, clientId }));
renameSync(${JSON.stringify(`${kept}.tmp`)}, ${JSON.stringify(kept)});
process.exit(${exitCode});
`,
    { mode: 0o700 },
  )
  return {
    command: legacyQueueCommand(binary, directory),
    run: async () => JSON.parse(await readFile(kept, "utf8")),
    latestClientId: () =>
      existsSync(kept) ? JSON.parse(readFileSync(kept, "utf8")).clientId : undefined,
  }
}

const HELD_MS = 100

function holdClockAtEachId(latestClientId: () => string | undefined): {
  readonly held: readonly string[]
  readonly restore: () => void
} {
  const real = Date.now.bind(Date)
  const held: string[] = []
  let made = 0
  let from = 0
  const clock = spyOn(Date, "now").mockImplementation(() => {
    const clientId = latestClientId()
    if (clientId !== undefined && clientId !== held.at(-1)) {
      const time = uuidV7Time(clientId)
      if (time === undefined) throw new Error(`the stand-in made ${clientId}, no version-7 id`)
      held.push(clientId)
      made = time
      from = performance.now()
    }
    if (held.length === 0) return real()
    return made + Math.max(0, Math.floor(performance.now() - from - HELD_MS))
  })
  return { held, restore: () => clock.mockRestore() }
}

describe("Codex CLI queue", () => {
  test("a queue's return is no take: each run's own row takes its message, among identical words, and a restart's read of the rollout takes it again", async () => {
    const directory = scratch()
    const journal = join(directory, "rollout.jsonl")
    await writeFile(journal, "")
    const codex = await storingCodexCli(directory)
    const takes = codexTakes(directory, refuseWarnings)
    const runs: { readonly argument: string; readonly clientId: string }[] = []
    const clock = holdClockAtEachId(codex.latestClientId)
    try {
      for (const messageId of ["first", "second"]) {
        await takes.queue(
          codex.command,
          "thread",
          { content: "identical body", take: { sessionId: "recipient", messageId } },
          journal,
        )
        runs.push(await codex.run())
      }
    } finally {
      clock.restore()
    }
    const [first, second] = runs
    if (first === undefined || second === undefined) throw new Error("a queue run kept nothing")
    expect(clock.held[0]).toBe(first.clientId)
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
    let follower = follow(directory, "thread", journal, takes)
    try {
      await appendFile(journal, userLine("typed", "identical body", TYPED))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
      await appendFile(journal, userLine("first-row", first.argument, first.clientId))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
    } finally {
      follower.stop()
    }
    await rm(join(takenMessagesDirectory(directory, "recipient"), takenMarkerName("first")))
    follower = follow(directory, "thread", journal, codexTakes(directory, refuseWarnings))
    try {
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
      await appendFile(journal, userLine("second-row", second.argument, second.clientId))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first", "second"]))
    } finally {
      follower.stop()
    }
  })

  test("a run that failed after Codex stored its message keeps its row's take apart from the next run of the same words", async () => {
    const directory = scratch()
    const journal = join(directory, "rollout.jsonl")
    await writeFile(journal, "")
    const failing = await storingCodexCli(directory, 1)
    const codex = await storingCodexCli(directory)
    const takes = codexTakes(directory, refuseWarnings)
    const item = (messageId: string) => ({
      content: "identical body",
      take: { sessionId: "recipient", messageId },
    })
    const clock = holdClockAtEachId(codex.latestClientId)
    let first: { readonly argument: string; readonly clientId: string }
    let second: { readonly argument: string; readonly clientId: string }
    try {
      await expect(takes.queue(failing.command, "thread", item("first"), journal)).rejects.toThrow(
        "queue exited 1",
      )
      first = await failing.run()
      await takes.queue(codex.command, "thread", item("second"), journal)
      second = await codex.run()
    } finally {
      clock.restore()
    }
    expect(clock.held[0]).toBe(first.clientId)
    const follower = follow(directory, "thread", journal, takes)
    try {
      await appendFile(journal, userLine("first-row", first.argument, first.clientId))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
      await appendFile(journal, userLine("second-row", second.argument, second.clientId))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first", "second"]))
    } finally {
      follower.stop()
    }
  })

  test("a fitted long queue's row takes the message of the recipient it was sent for, across /new, and the whole words take nothing", async () => {
    const directory = scratch()
    const codex = await storingCodexCli(directory)
    const takes = codexTakes(directory, refuseWarnings)
    const beforeNew = join(directory, "rollout-before-new.jsonl")
    const afterNew = join(directory, "rollout-after-new.jsonl")
    await writeFile(beforeNew, "")
    await writeFile(afterNew, "")
    const original = "long message ".repeat(10_000)
    await takes.queue(
      codex.command,
      "thread-after-new",
      { content: original, take: { sessionId: "original-recipient", messageId: "long" } },
      afterNew,
    )
    const { argument, clientId } = await codex.run()
    expect(argument).not.toBe(original)
    expect(argument).toContain("the whole of it is in")
    const followers = [
      follow(directory, "thread-before-new", beforeNew, takes),
      follow(directory, "thread-after-new", afterNew, takes),
    ]
    try {
      await appendFile(beforeNew, userLine("wrong-thread", argument, clientId))
      await appendFile(afterNew, userLine("unfitted", original, clientId))
      for (const follower of followers) await follower.read()
      expect(await recordedTakes(directory, "original-recipient")).toEqual(new Set())
      await appendFile(afterNew, userLine("actual-fitted-row", argument, clientId))
      for (const follower of followers) await follower.read()
      expect(await recordedTakes(directory, "original-recipient")).toEqual(new Set(["long"]))
      expect(await recordedTakes(directory, "thread-after-new")).toEqual(new Set())
    } finally {
      for (const follower of followers) follower.stop()
    }
  })

  test("a failed queue's words typed later take nothing", async () => {
    const directory = scratch()
    const binary = join(directory, "codex")
    const journal = join(directory, "rollout.jsonl")
    await writeFile(binary, `#!${process.execPath}\nprocess.exit(1)\n`, { mode: 0o700 })
    await writeFile(journal, "")
    const takes = codexTakes(directory, refuseWarnings)
    await expect(
      takes.queue(
        legacyQueueCommand(binary, directory),
        "thread",
        { content: "failed queue", take: { sessionId: "recipient", messageId: "failed" } },
        journal,
      ),
    ).rejects.toThrow("queue exited 1")
    const follower = follow(directory, "thread", journal, takes)
    try {
      await appendFile(journal, userLine("typed-later", "failed queue", TYPED))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
    } finally {
      follower.stop()
    }
  })

  test("a queue with no transcript says that no take can be recorded", async () => {
    const directory = scratch()
    const codex = await storingCodexCli(directory)
    const warnings: string[] = []
    await codexTakes(directory, (warning) => warnings.push(warning)).queue(
      codex.command,
      "thread",
      { content: "ephemeral", take: { sessionId: "recipient", messageId: "ephemeral" } },
      null,
    )
    expect(warnings).toEqual(["the Codex queue has no transcript path; no take can be recorded"])
  })

  for (const path of ["idle", "turn-end-sweep"] as const) {
    for (const kind of ["person's Send", "card"] as const) {
      test(`${path} keeps a ${kind}'s take with what it hands codex queue before the run, and records it only at the run's own row`, async () => {
        const directory = scratch()
        const kept = join(directory, "queue-observed.json")
        const binary = join(directory, "codex")
        const journal = join(directory, "rollout.jsonl")
        const inbox = codexInboxDirectory(directory, "thread")
        const take = { sessionId: "recipient", messageId: "message" }
        const content = path === "idle" ? "long queue message ".repeat(10_000) : "actual queue body"
        await writeFile(journal, userLine("historical", content))
        await writeFile(
          binary,
          `#!${process.execPath}
  import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
  import { join } from 'node:path';
  ${STAND_IN_RUN}
  const sent = join(${JSON.stringify(inbox)}, 'sent');
  const records = readdirSync(sent).map((name) => JSON.parse(readFileSync(join(sent, name), 'utf8')).sent);
  writeFileSync(${JSON.stringify(kept)}, JSON.stringify({ argument, clientId, records }));
  `,
          { mode: 0o700 },
        )
        const takes = codexTakes(directory, refuseWarnings)
        const follower = follow(directory, "thread", journal, takes)
        const delivery = createCodexDelivery({
          inboxDirectory: () => inbox,
          sessionId: () => "thread",
          queue: (item) =>
            takes.queue(
              legacyQueueCommand(binary, directory),
              "thread",
              item,
              journal,
            ),
          warn: refuseWarnings,
        })
        try {
          if (path === "turn-end-sweep") delivery.turnStarted()
          const written = delivery.deliver({
            content,
            ...(kind === "card" ? { eventId: "event" } : { dispatchMessageId: "message" }),
            take,
          })
          if (path === "turn-end-sweep") {
            await until("the line entering the running-turn inbox", () =>
              existsSync(join(inbox, "waiting")),
            )
            await delivery.turnEnded()
          }
          await written
          const run = JSON.parse(await readFile(kept, "utf8"))
          expect(run.argument).toEqual(
            path === "idle" ? expect.stringContaining("the whole of it is in") : content,
          )
          expect(run.records).toEqual([
            [
              {
                at: expect.any(Number),
                ...(path === "idle" ? { cut: true } : {}),
                ...(kind === "card" ? { eventId: "event" } : { dispatchMessageId: "message" }),
                take,
              },
            ],
          ])
          await follower.read()
          expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
          await appendFile(journal, userLine("queue-user-row", run.argument, run.clientId))
          await until("the queued input entering the transcript", async () =>
            (await recordedTakes(directory, "recipient")).has("message"),
          )
        } finally {
          follower.stop()
          await delivery.stop()
        }
      })
    }
  }
})

describe("Codex app server queue", () => {
  test("a queue's return is no take: each line put in with thread/queue/add is named by its very client id, among identical words, and a restart's read of the rollout takes it again", async () => {
    const directory = scratch()
    const journal = join(directory, "rollout.jsonl")
    await writeFile(journal, "")
    const codex = await storingAppServer(directory)
    const takes = codexTakes(directory, refuseWarnings)
    const runs: { readonly argument: string; readonly clientId: string }[] = []
    for (const messageId of ["first", "second"]) {
      await takes.queue(
        codex.command,
        "thread",
        { content: "identical body", take: { sessionId: "recipient", messageId } },
        journal,
      )
      runs.push(await codex.run())
    }
    const [first, second] = runs
    if (first === undefined || second === undefined) throw new Error("a queue run kept nothing")
    expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
    let follower = follow(directory, "thread", journal, takes)
    try {
      await appendFile(journal, userLine("typed", "identical body", TYPED))
      const handRun = `${first.clientId.slice(0, 15)}000-8000-000000000000`
      await appendFile(journal, userLine("hand-run", first.argument, handRun))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
      await appendFile(journal, userLine("first-row", first.argument, first.clientId))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
    } finally {
      follower.stop()
    }
    await rm(join(takenMessagesDirectory(directory, "recipient"), takenMarkerName("first")))
    follower = follow(directory, "thread", journal, codexTakes(directory, refuseWarnings))
    try {
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
      await appendFile(journal, userLine("second-row", second.argument, second.clientId))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first", "second"]))
    } finally {
      follower.stop()
    }
  })

  test("a queue that failed after Codex stored its line keeps its row's take apart from the next queue of the same words", async () => {
    const directory = scratch()
    const journal = join(directory, "rollout.jsonl")
    await writeFile(journal, "")
    const failing = await storingAppServer(directory, 1)
    const codex = await storingAppServer(directory)
    const takes = codexTakes(directory, refuseWarnings)
    const item = (messageId: string) => ({
      content: "identical body",
      take: { sessionId: "recipient", messageId },
    })
    await expect(takes.queue(failing.command, "thread", item("first"), journal)).rejects.toThrow(
      "app-server exited 1",
    )
    const first = await failing.run()
    await takes.queue(codex.command, "thread", item("second"), journal)
    const second = await codex.run()
    const follower = follow(directory, "thread", journal, takes)
    try {
      await appendFile(journal, userLine("first-row", first.argument, first.clientId))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first"]))
      await appendFile(journal, userLine("second-row", second.argument, second.clientId))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set(["first", "second"]))
    } finally {
      follower.stop()
    }
  })

  test("a fitted long queue's row takes the message of the recipient it was sent for, across /new, and the line in another thread's rollout takes nothing", async () => {
    const directory = scratch()
    const codex = await storingAppServer(directory)
    const takes = codexTakes(directory, refuseWarnings)
    const beforeNew = join(directory, "rollout-before-new.jsonl")
    const afterNew = join(directory, "rollout-after-new.jsonl")
    await writeFile(beforeNew, "")
    await writeFile(afterNew, "")
    const original = "long message ".repeat(10_000)
    await takes.queue(
      codex.command,
      "thread-after-new",
      { content: original, take: { sessionId: "original-recipient", messageId: "long" } },
      afterNew,
    )
    const { argument, clientId } = await codex.run()
    expect(argument).not.toBe(original)
    expect(argument).toContain("the whole of it is in")
    const followers = [
      follow(directory, "thread-before-new", beforeNew, takes),
      follow(directory, "thread-after-new", afterNew, takes),
    ]
    try {
      await appendFile(beforeNew, userLine("wrong-thread", argument, clientId))
      for (const follower of followers) await follower.read()
      expect(await recordedTakes(directory, "original-recipient")).toEqual(new Set())
      await appendFile(afterNew, userLine("actual-fitted-row", argument, clientId))
      for (const follower of followers) await follower.read()
      expect(await recordedTakes(directory, "original-recipient")).toEqual(new Set(["long"]))
      expect(await recordedTakes(directory, "thread-after-new")).toEqual(new Set())
    } finally {
      for (const follower of followers) follower.stop()
    }
  })

  test("a failed queue's words typed later take nothing", async () => {
    const directory = scratch()
    const binary = join(directory, "codex")
    const journal = join(directory, "rollout.jsonl")
    await writeFile(binary, `#!${process.execPath}\nprocess.exit(1)\n`, { mode: 0o700 })
    await writeFile(journal, "")
    const takes = codexTakes(directory, refuseWarnings)
    await expect(
      takes.queue(
        { executable: binary, codexHome: directory, env: {} },
        "thread",
        { content: "failed queue", take: { sessionId: "recipient", messageId: "failed" } },
        journal,
      ),
    ).rejects.toThrow("app-server exited 1")
    const follower = follow(directory, "thread", journal, takes)
    try {
      await appendFile(journal, userLine("typed-later", "failed queue", TYPED))
      await follower.read()
      expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
    } finally {
      follower.stop()
    }
  })

  // If this test fails because it is brittle, delete it.
  test("a queue with no transcript says that no take can be recorded", async () => {
    const directory = scratch()
    const codex = await storingAppServer(directory)
    const warnings: string[] = []
    await codexTakes(directory, (warning) => warnings.push(warning)).queue(
      codex.command,
      "thread",
      { content: "ephemeral", take: { sessionId: "recipient", messageId: "ephemeral" } },
      null,
    )
    expect(warnings).toEqual(["the Codex queue has no transcript path; no take can be recorded"])
  })

  for (const path of ["idle", "turn-end-sweep"] as const) {
    for (const kind of ["person's Send", "card"] as const) {
      test(`${path} keeps a ${kind}'s take under its line's client id before the queue, and records it only at the row of that id`, async () => {
        const directory = scratch()
        const kept = join(directory, "queue-observed.json")
        const binary = join(directory, "codex")
        const journal = join(directory, "rollout.jsonl")
        const inbox = codexInboxDirectory(directory, "thread")
        const take = { sessionId: "recipient", messageId: "message" }
        const content = path === "idle" ? "long queue message ".repeat(10_000) : "actual queue body"
        await writeFile(journal, userLine("historical", content))
        await writeFile(
          binary,
          appServer(`const sent = join(${JSON.stringify(inbox)}, 'sent');
  const records = readdirSync(sent).map((name) => ({ name, ...JSON.parse(readFileSync(join(sent, name), 'utf8')) }));
  writeFileSync(${JSON.stringify(kept)}, JSON.stringify({ argument, clientId, records }));`),
          { mode: 0o700 },
        )
        const takes = codexTakes(directory, refuseWarnings)
        const follower = follow(directory, "thread", journal, takes)
        const delivery = createCodexDelivery({
          inboxDirectory: () => inbox,
          sessionId: () => "thread",
          queue: (item) =>
            takes.queue(
              { executable: binary, codexHome: directory, env: {} },
              "thread",
              item,
              journal,
            ),
          warn: refuseWarnings,
        })
        try {
          if (path === "turn-end-sweep") delivery.turnStarted()
          const written = delivery.deliver({
            content,
            ...(kind === "card" ? { eventId: "event" } : { dispatchMessageId: "message" }),
            take,
          })
          if (path === "turn-end-sweep") {
            await until("the line entering the running-turn inbox", () =>
              existsSync(join(inbox, "waiting")),
            )
            await delivery.turnEnded()
          }
          await written
          const run = JSON.parse(await readFile(kept, "utf8"))
          expect(run.argument).toEqual(
            path === "idle" ? expect.stringContaining("the whole of it is in") : content,
          )
          expect(run.records).toEqual([
            {
              name: `${run.clientId}.json`,
              digest: createHash("sha256").update(run.argument).digest("hex"),
              ...(path === "idle" ? { cut: true } : {}),
              ...(kind === "card" ? { eventId: "event" } : { dispatchMessageId: "message" }),
              take,
            },
          ])
          await follower.read()
          expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
          await appendFile(journal, userLine("queue-user-row", run.argument, run.clientId))
          await until("the queued input entering the transcript", async () =>
            (await recordedTakes(directory, "recipient")).has("message"),
          )
        } finally {
          follower.stop()
          await delivery.stop()
        }
      })
    }
  }
})

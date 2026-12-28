import { expect, spyOn, test } from "bun:test"
import { existsSync, readFileSync } from "node:fs"
import { appendFile, mkdir, readdir, readFile, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { createStoreHold } from "@legion/envoy-client/host/record-delivery"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { CodexCommand } from "../src/codex/codex-cli"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { followRollout } from "../src/codex/codex-history"
import { codexHostRecordsFile, createCodexHostRecords } from "../src/codex/codex-host-records"
import { codexInboxDirectory, putInbox, takeInbox, uuidV7Time } from "../src/codex/codex-inbox"
import { type CodexTakes, codexTakes } from "../src/codex/codex-takes"
import type { TranscriptFollower } from "../src/codex/codex-transcript"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import { takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { codexConversations, inputRows, NO_ANSWER } from "./codex-record-fixture"
import { recordedTakes } from "./recorded-takes"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-takes")
const openConversation = codexConversations()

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
const HOOK_THREAD = "019bff36-a138-7711-84e7-8179c9080710"

const STAND_IN_RUN = `
const time = Date.now().toString(16).padStart(12, '0');
const clientId = time.slice(0, 8) + '-' + time.slice(8) + '-7d5e-9a41-6c0e3b2f8a17';
const argument = process.argv.find((word) => word.startsWith('--message=')).slice('--message='.length);
`

async function storingCodex(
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
    command: { executable: binary, codexHome: directory, env: {} },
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

function follow(
  directory: string,
  thread: string,
  path: string,
  takes: CodexTakes,
): TranscriptFollower {
  return followRollout({
    inboxDirectory: codexInboxDirectory(directory, thread),
    onEvent: (event) => takes.observe(event),
    path,
    stream: undefined,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
}

function refuseWarnings(warning: string): never {
  throw new Error(warning)
}

test("a queue's return is no take: each run's own row takes its message, among identical words, and a restart's read of the rollout takes it again", async () => {
  const directory = scratch()
  const journal = join(directory, "rollout.jsonl")
  await writeFile(journal, "")
  const codex = await storingCodex(directory)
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
  const failing = await storingCodex(directory, 1)
  const codex = await storingCodex(directory)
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
  const codex = await storingCodex(directory)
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
      { executable: binary, codexHome: directory, env: {} },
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

// If this test fails because it is brittle, delete it.
test("a queue with no transcript says that no take can be recorded", async () => {
  const directory = scratch()
  const codex = await storingCodex(directory)
  const warnings: string[] = []
  await codexTakes(directory, (warning) => warnings.push(warning)).queue(
    codex.command,
    "thread",
    { content: "ephemeral", take: { sessionId: "recipient", messageId: "ephemeral" } },
    null,
  )
  expect(warnings).toEqual(["the Codex queue has no transcript path; no take can be recorded"])
})

test("a queue run whose record waits when the session ends saves nothing and queues nothing", async () => {
  const directory = scratch()
  const codex = await storingCodex(directory)
  const thread = "01a2b5d3-56bd-7681-b489-339810d0ce49"
  const file = codexHostRecordsFile(directory, thread)
  const locked = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const holder = withHostFileLock(file, async () => {
    locked.resolve()
    await release.promise
  })
  await locked.promise
  const steps = hostFileSteps()
  const stopping = new AbortController()
  const records = createCodexHostRecords({
    binding: { sessionId: thread, journalId: thread },
    codexHome: directory,
    stateDirectory: directory,
    steps,
  })
  const queued = codexTakes(directory, () => undefined, {
    sessionOf: (thread) => thread,
    of: () => records,
    hold: () => undefined,
    signal: stopping.signal,
  })
    .queue(
      codex.command,
      thread,
      {
        content: "a person's words",
        identity: {
          sessionId: thread,
          source: "dispatch",
          person: {
            resource: "message",
            id: "message-1",
            attempt: 1,
            mode: "steer",
            target: `session:${thread}`,
          },
        },
      },
      null,
    )
    .then(
      () => "queued",
      () => "ended",
    )
  try {
    stopping.abort()
    await steps.end()
    release.resolve()
    await holder
    expect(await queued).toBe("ended")
    expect(existsSync(file)).toBe(false)
    expect(codex.latestClientId()).toBeUndefined()
  } finally {
    release.resolve()
    await records.close()
  }
})

test("a queue run waits while another call of its session gets no answer from the store", async () => {
  const directory = scratch()
  const codex = await storingCodex(directory)
  const thread = "01a2b5d3-56bd-7681-b489-339810d0ce49"
  const records = createCodexHostRecords({
    binding: { sessionId: thread, journalId: thread },
    codexHome: directory,
    stateDirectory: directory,
    steps: hostFileSteps(),
  })
  const retry = Promise.withResolvers<void>()
  const refused = Promise.withResolvers<void>()
  const hold = createStoreHold({
    awaitRetry: () => {
      refused.resolve()
      return retry.promise
    },
  })
  let answers = false
  const other = hold.ask(
    async () =>
      answers ? { kind: "found" as const } : { kind: "unavailable" as const, reason: "full" },
    (work) => work,
  )
  await refused.promise
  const reached = Promise.withResolvers<void>()
  const queued = codexTakes(directory, refuseWarnings, {
    sessionOf: (thread) => thread,
    of: () => records,
    hold: () => ({
      waiting: hold.waiting,
      ask(question, until) {
        reached.resolve()
        return hold.ask(question, until)
      },
    }),
    signal: new AbortController().signal,
  }).queue(
    codex.command,
    thread,
    {
      content: "a person's words",
      identity: {
        sessionId: thread,
        source: "dispatch",
        person: {
          resource: "message",
          id: "message-1",
          attempt: 1,
          mode: "steer",
          target: `session:${thread}`,
        },
      },
    },
    null,
  )
  try {
    await Promise.race([reached.promise, queued])
    expect({ waiting: hold.waiting(), client: codex.latestClientId() }).toEqual({
      waiting: true,
      client: undefined,
    })
    answers = true
    retry.resolve()
    await other
    await queued
    expect((await codex.run()).argument).toBe("a person's words")
  } finally {
    answers = true
    retry.resolve()
    await records.close()
  }
})

test("the inbox's taken rename is not take evidence", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, "thread")
  await putInbox(inbox, { content: "card", take: { sessionId: "recipient", messageId: "card" } })
  expect(await takeInbox(inbox, "hook")).toHaveLength(1)
  expect(await recordedTakes(directory, "recipient")).toEqual(new Set())
})

test("a person's queue run in a pod's thread is saved under the pod's session", async () => {
  const directory = scratch()
  const codex = await storingCodex(directory)
  const sessionId = "019c0000-1234-7000-8000-000000000001"
  const binding = { sessionId, journalId: sessionId }
  const records = createCodexHostRecords({
    binding,
    thread: HOOK_THREAD,
    codexHome: directory,
    stateDirectory: directory,
    steps: hostFileSteps(),
  })
  const target = `session:${sessionId}`
  const person = {
    resource: "message",
    id: "message-1",
    attempt: 1,
    mode: "steer",
    target,
  } as const
  try {
    await codexTakes(directory, refuseWarnings, {
      sessionOf: () => sessionId,
      of: (session) => (session === sessionId ? records : undefined),
      hold: () => undefined,
      signal: new AbortController().signal,
    }).queue(
      codex.command,
      HOOK_THREAD,
      { content: "Ship it.", identity: { sessionId, source: "dispatch", person } },
      null,
    )
    const read = await records.read(binding)
    if (read.kind !== "found") throw new Error(`the run was not saved: ${JSON.stringify(read)}`)
    expect([...read.value.personAttributions.values()]).toEqual([
      expect.objectContaining({ ...person, recipient: sessionId, queueOutcome: "queued" }),
    ])
  } finally {
    await records.close()
  }
})

test("PostToolUse in a pod's thread leaves a take to the records of the pod's session", async () => {
  const directory = scratch()
  const sessionId = "019c0000-1234-7000-8000-000000000001"
  await mkdir(join(directory, "codex-host-records"))
  await writeFile(codexHostRecordsFile(directory, sessionId), "")
  const inbox = codexInboxDirectory(directory, HOOK_THREAD)
  await putInbox(inbox, { content: "Ship it.", dispatchMessageId: "message-1" })
  const child = Bun.spawn(
    [process.execPath, join(import.meta.dir, "../hooks/codex-tool-hook.ts")],
    {
      env: {
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: directory,
        AGENT_SESSION_OMP_ID: sessionId,
        ...NO_TRANSPILER_CACHE,
      },
      stdin: new TextEncoder().encode(
        JSON.stringify({
          session_id: HOOK_THREAD,
          transcript_path: join(directory, `rollout-2026-01-02T03-04-05-${HOOK_THREAD}.jsonl`),
        }),
      ),
      stdout: "pipe",
      stderr: "inherit",
    },
  )
  expect(await new Response(child.stdout).text()).toContain("Ship it.")
  expect(await child.exited).toBe(0)
  expect(await readdir(join(directory, "turns")).catch(() => [])).toEqual([])
})

for (const [flush, person] of [
  ["success", false],
  ["success", true],
  ["success", "legacy"],
  ["failure", false],
] as const) {
  test(`PostToolUse ${person === "legacy" ? "legacy person turn" : person ? "person turn" : "card"} records only after stdout flush ${flush}`, async () => {
    const directory = scratch()
    const inbox = codexInboxDirectory(directory, HOOK_THREAD)
    const recipient = person === "legacy" ? HOOK_THREAD : "original-recipient"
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
    const child = Bun.spawn(
      [
        process.execPath,
        "--preload",
        preload,
        join(import.meta.dir, "../hooks/codex-tool-hook.ts"),
      ],
      {
        env: { PATH: process.env["PATH"] ?? "", PLUGIN_DATA: directory, ...NO_TRANSPILER_CACHE },
        stdin: new TextEncoder().encode(
          JSON.stringify({
            session_id: HOOK_THREAD,
            transcript_path: join(
              directory,
              "sessions",
              `rollout-2026-01-02T03-04-05-${HOOK_THREAD}.jsonl`,
            ),
          }),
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
      child.kill()
      await child.exited
      await output
      await errors
    }
  })
}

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

test("recovers a delayed completed client id after restart", async () => {
  const run = openConversation("01a2b5d3-56bd-7681-b489-339810d0ce49")
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const sends = {
    taken: run.person("019c0000-0000-7000-8000-000000000001", "Ship it."),
    waiting: run.person("019c0000-0000-7000-8000-000000000002", "Ship it."),
  }
  const taken = await run.handOver(sends.taken, NO_ANSWER)
  await run.handOver(sends.waiting, NO_ANSWER)
  await run.kill()
  const takenAt = Date.now() + 45_000
  journal.append(...inputRows(taken.message, taken.clientId, takenAt))
  await run.start(journal)
  expect(await run.fates(sends)).toEqual({ taken: "done", waiting: "queued" })
})

import { expect, jest, spyOn, test } from "bun:test"
import { existsSync, readFileSync } from "node:fs"
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { digestOfWords } from "@legion/envoy-client/host/identity"
import { createStoreHold } from "@legion/envoy-client/host/record-delivery"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { CodexCommand } from "../src/codex/codex-cli"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import { codexHostRecordsFile, createCodexHostRecords } from "../src/codex/codex-host-records"
import {
  codexInboxDirectory,
  inboxDeliveries,
  putInbox,
  takeInbox,
  uuidV7Time,
} from "../src/codex/codex-inbox"
import { type CodexTakeRecords, codexTakes } from "../src/codex/codex-takes"
import { transcriptReader } from "../src/codex/codex-transcript"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import { StartupDeferral } from "../src/startup-deferral"
import { queueAppServer } from "./codex-queue-standin"
import { codexConversations, inputRows, NO_ANSWER, writeRollout } from "./codex-record-fixture"
import { recordedTakes } from "./recorded-takes"
import { takenIsShown } from "./taken-is-shown"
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

function refuseWarnings(warning: string): never {
  throw new Error(warning)
}

const NO_PERSON_RUNS: CodexTakeRecords = {
  sessionOf: (thread) => thread,
  of: () => {
    throw new Error("the run of a card asked for the records")
  },
  hold: () => undefined,
  process: () => ({ pid: process.pid }),
  standing: () => ({ isPod: false, role: "none" }),
  signal: new AbortController().signal,
}

test.each([0, 1])(
  "the row of a run that exits with %d names its message, and the next run of the same words names its own",
  async (exitCode) => {
    const directory = scratch()
    const earlier = await storingCodex(directory, exitCode)
    const later = await storingCodex(directory)
    const takes = codexTakes(directory, refuseWarnings, NO_PERSON_RUNS)
    const item = (dispatchMessageId: string) => ({ content: "identical body", dispatchMessageId })
    const runs: { readonly argument: string; readonly clientId: string }[] = []
    const clock = holdClockAtEachId(later.latestClientId)
    try {
      const running = takes.queue(earlier.command, HOOK_THREAD, item("first"))
      if (exitCode === 0) await running
      else await expect(running).rejects.toThrow(`queue exited ${exitCode}`)
      runs.push(await earlier.run())
      await takes.queue(later.command, HOOK_THREAD, item("second"))
      runs.push(await later.run())
    } finally {
      clock.restore()
    }
    expect(clock.held[0]).toBe(runs[0]?.clientId ?? "")
    const read = transcriptReader(inboxDeliveries(codexInboxDirectory(directory, HOOK_THREAD)))
    const rows = runs.flatMap(({ argument, clientId }) =>
      read(userLine(clientId, argument, clientId)),
    )
    expect(rows).toMatchObject([{ dispatchMessageId: "first" }, { dispatchMessageId: "second" }])
  },
)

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
    process: () => ({ pid: process.pid }),
    standing: () => ({ isPod: false, role: "none" }),
    signal: stopping.signal,
  })
    .queue(codex.command, thread, {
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
    })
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
    process: () => ({ pid: process.pid }),
    standing: () => ({ isPod: false, role: "none" }),
    signal: new AbortController().signal,
  }).queue(codex.command, thread, {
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
  })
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

test("a store whose every save comes too late for a queue run is refused as an outage, and the run goes on once a save is in time", async () => {
  const directory = scratch()
  const thread = "01a2b5d3-56bd-7681-b489-339810d0ce49"
  const told: string[] = []
  const steps = hostFileSteps()
  const records = createCodexHostRecords({
    binding: { sessionId: thread, journalId: thread },
    codexHome: directory,
    stateDirectory: directory,
    steps: {
      ...steps,
      async run(step) {
        const done = await steps.run(step)
        if (told.length < 6) jest.advanceTimersByTime(11_000)
        return done
      },
    },
  })
  const hold = createStoreHold({
    awaitRetry: () => Promise.reject(new Error("the save was refused")),
    refused: ({ reason }) => told.push(reason),
    answered: () => told.push("answered"),
  })
  const person = {
    resource: "message",
    id: "message-1",
    attempt: 1,
    mode: "steer",
    target: `session:${thread}`,
  } as const
  jest.useFakeTimers()
  try {
    const saved = await hold.ask(
      () =>
        records.recordRun({ sessionId: thread, source: "dispatch", person }, "words", undefined),
      (work) => work,
    )
    expect(saved.kind).toBe("found")
    expect(told).toEqual([
      ...[5, 10, 15, 20, 25, 30].map((s) => `the store has not answered for ${s} seconds`),
      "answered",
    ])
  } finally {
    jest.useRealTimers()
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
      of: (session) => {
        if (session !== sessionId) throw new Error(`no records of ${session}`)
        return records
      },
      hold: () => undefined,
      process: () => ({ pid: process.pid }),
      standing: () => ({ isPod: false, role: "none" }),
      signal: new AbortController().signal,
    }).queue(codex.command, HOOK_THREAD, {
      content: "Ship it.",
      identity: { sessionId, source: "dispatch", person },
    })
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
    test(`${path} keeps which ${kind} it hands codex queue before the run, so that the run's row can name it`, async () => {
      const directory = scratch()
      const kept = join(directory, "queue-observed.json")
      const binary = join(directory, "codex")
      const inbox = codexInboxDirectory(directory, "thread")
      const content = path === "idle" ? "long queue message ".repeat(10_000) : "actual queue body"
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
      const takes = codexTakes(directory, refuseWarnings, NO_PERSON_RUNS)
      const delivery = createCodexDelivery({
        answer: takenIsShown,
        inboxDirectory: () => inbox,
        sessionId: () => "thread",
        queue: (item) =>
          takes.queue({ executable: binary, codexHome: directory, env: {} }, "thread", item),
        warn: refuseWarnings,
      })
      try {
        if (path === "turn-end-sweep") delivery.turnStarted()
        const written = delivery.deliver({
          content,
          ...(kind === "card" ? { eventId: "event" } : { dispatchMessageId: "message" }),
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
            },
          ],
        ])
      } finally {
        await delivery.stop()
      }
    })
  }
}

test("a message of the session that a thread's switch has just named waits until the plugin follows that thread", async () => {
  const directory = scratch()
  const asked = codexTakes(directory, refuseWarnings, NO_PERSON_RUNS).isWithCodex(
    { executable: join(directory, "codex"), codexHome: directory, env: {} },
    HOOK_THREAD,
    {
      content: "words",
      cardIdentity: { sessionId: "the-resumed-thread", source: "github", eventId: "evt-early" },
    },
    () => undefined,
  )
  await expect(asked).rejects.toBeInstanceOf(StartupDeferral)
})

test("a message that is recorded as handled while the plugin waits for Codex's queue is not handed over again", async () => {
  const directory = scratch()
  const calls = join(directory, "calls")
  await mkdir(join(calls, "1"), { recursive: true })
  await writeFile(
    join(calls, "1", "args"),
    ["queue", "--thread", HOOK_THREAD, "--message=words"].join("\0"),
  )
  const executable = join(directory, "codex")
  await writeFile(executable, `#!/bin/sh\n${queueAppServer(calls)}\n`, { mode: 0o700 })
  const binding = { sessionId: HOOK_THREAD, journalId: HOOK_THREAD }
  const records = createCodexHostRecords({
    binding,
    codexHome: directory,
    stateDirectory: directory,
    steps: hostFileSteps(),
  })
  const identity = {
    sessionId: HOOK_THREAD,
    source: "agent",
    eventId: "evt-held",
    sender: "ses_peer",
    wordsDigest: digestOfWords("words"),
  }
  const host = { pid: process.pid }
  const rollout = writeRollout(directory, { thread: HOOK_THREAD, made: 1 })
  const warnings: string[] = []
  try {
    await records.recordHeld(identity, "words", HOOK_THREAD, host)
    const waits = Promise.withResolvers<void>()
    const asked = codexTakes(directory, (text) => warnings.push(text), {
      sessionOf: (thread) => thread,
      of: () => records,
      hold: () => undefined,
      process: () => host,
      standing: () => ({ isPod: false, role: "none" }),
      signal: new AbortController().signal,
    }).isWithCodex(
      { executable, codexHome: directory, env: {} },
      HOOK_THREAD,
      { content: "words", cardIdentity: identity },
      waits.resolve,
    )
    await Promise.race([waits.promise, asked])
    const saved = await records.append(binding, [
      {
        format: 1,
        required: true,
        ...binding,
        id: "handled-elsewhere",
        recordedAt: Date.now(),
        kind: "completion",
        payload: {
          identity,
          confirmation: "confirmed",
          outcome: { kind: "passed-over", shown: false, reason: "another process handled it" },
        },
      },
    ])
    expect(saved.kind).toBe("committed")
    await expect(asked).rejects.toBeInstanceOf(StartupDeferral)
    expect(warnings).toEqual([])
  } finally {
    rollout.close()
    await records.close()
  }
})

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
  await run.start(journal, { preload: run.clockAhead() })
  expect(await run.fates(sends)).toEqual({ taken: "done", waiting: "queued" })
})

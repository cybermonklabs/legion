import { expect, jest, onTestFinished, spyOn, test } from "bun:test"
import { existsSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { digestOfWords } from "@legion/envoy-client/host/identity"
import { createStoreHold } from "@legion/envoy-client/host/record-delivery"
import { memoryRoot } from "@legion/test-fixtures/memory-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled as settledBeforeDeadline, until } from "@legion/test-fixtures/wait"
import type { CameBy } from "../src/came-by-move"
import { type CodexCommand, CodexQueueRefusedError } from "../src/codex/codex-cli"
import type { SettleHelp } from "../src/codex/codex-delivery"
import { codexHostRecordsFile, createCodexHostRecords } from "../src/codex/codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  inboxContext,
  inboxDeliveries,
  putInbox,
  takeInbox,
  waitingItems,
  withdrawWaiting,
} from "../src/codex/codex-inbox"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { uuidV7Time } from "../src/codex/codex-run-claims"
import { codexSessionsBefore } from "../src/codex/codex-sessions-before"
import type { CodexTakeOptions } from "../src/codex/codex-takes"
import { transcriptReader } from "../src/codex/codex-transcript"
import { type ChannelSession, startChannelSession } from "../src/envoy-channel-server"
import { HeldElsewhereError } from "../src/held-elsewhere"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import * as keptFile from "../src/kept-file"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { StartupDeferral } from "../src/startup-deferral"
import {
  FakeNats,
  handoffTrigger,
  noInterest,
  optionsWithRecords,
  recordingClient,
} from "./channel-session-harness"
import { codexDelivery, settleAlone, takesOf } from "./codex-delivery-options"
import { QUEUE_FULL, queueAppServer, storeCall } from "./codex-queue-standin"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  NO_ANSWER,
  writeRollout,
} from "./codex-record-fixture"
import { recordedTakes } from "./recorded-takes"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-takes")
const memoryScratch = temporaryDirectories("codex-takes", { root: memoryRoot() })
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

const takesWithoutRecords = (stateDirectory: string, command: () => CodexCommand) =>
  takesOf({
    stateDirectory,
    command,
    warn: refuseWarnings,
    of: () => {
      throw new Error("a message without a name asked for the records")
    },
  })

test.each([0, 1])(
  "the row of a run that exits with %d names its message, and the next run of the same words names its own",
  async (exitCode) => {
    const directory = scratch()
    const earlier = await storingCodex(directory, exitCode)
    const later = await storingCodex(directory)
    let command = earlier.command
    const takes = takesWithoutRecords(directory, () => command)
    const item = (dispatchMessageId: string) => ({ content: "identical body", dispatchMessageId })
    const runs: { readonly argument: string; readonly clientId: string }[] = []
    const clock = holdClockAtEachId(later.latestClientId)
    try {
      const running = takes.queue(HOOK_THREAD, item("first"))
      if (exitCode === 0) await running
      else await expect(running).rejects.toThrow(`queue exited ${exitCode}`)
      runs.push(await earlier.run())
      command = later.command
      await takes.queue(HOOK_THREAD, item("second"))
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
  const queued = takesOf({
    stateDirectory: directory,
    command: () => codex.command,
    of: () => records,
    signal: stopping.signal,
  })
    .queue(thread, {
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
  const queued = takesOf({
    stateDirectory: directory,
    command: () => codex.command,
    warn: refuseWarnings,
    of: () => records,
    hold: () => ({
      waiting: hold.waiting,
      ask(question, until) {
        reached.resolve()
        return hold.ask(question, until)
      },
    }),
  }).queue(thread, {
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
    await takesOf({
      stateDirectory: directory,
      command: () => codex.command,
      warn: refuseWarnings,
      sessionOf: () => sessionId,
      of: (session) => {
        if (session !== sessionId) throw new Error(`no records of ${session}`)
        return records
      },
    }).queue(HOOK_THREAD, {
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
      const command = { executable: binary, codexHome: directory, env: {} }
      const takes = takesWithoutRecords(directory, () => command)
      const delivery = codexDelivery({
        inboxDirectory: () => inbox,
        sessionId: () => "thread",
        queue: (item) => takes.queue("thread", item),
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
  const takes = takesWithoutRecords(directory, () => {
    throw new Error("nothing asks Codex's queue")
  })
  const item = {
    content: "words",
    cardIdentity: { sessionId: "the-resumed-thread", source: "github", eventId: "evt-early" },
  }
  const asked = takes.settle(HOOK_THREAD, item, settleAlone)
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
    const asked = takesOf({
      stateDirectory: directory,
      command: () => ({ executable, codexHome: directory, env: {} }),
      warn: (text) => warnings.push(text),
      of: () => records,
      process: () => host,
    }).settle(
      HOOK_THREAD,
      { content: "words", cardIdentity: identity },
      { ...settleAlone, waits: waits.resolve },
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

const LEFT = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const MOVED = "evt-moved"

async function movedSession(given: Partial<CodexTakeOptions> = {}, directory = scratch()) {
  const calls = join(directory, "calls")
  await mkdir(calls)
  const reads = join(directory, "codex")
  await writeFile(reads, `#!/bin/sh\n${queueAppServer(calls)}\n`, { mode: 0o700 })
  let executable = reads
  const rollouts = [LEFT, HOOK_THREAD].map((thread, made) =>
    writeRollout(directory, { thread, made: made + 1 }),
  )
  const stores = new Map(
    [LEFT, HOOK_THREAD].map((thread) => [
      thread,
      createCodexHostRecords({
        binding: { sessionId: thread, journalId: thread },
        codexHome: directory,
        stateDirectory: directory,
        steps: hostFileSteps(),
      }),
    ]),
  )
  const recordsOf = (thread: string) => {
    const store = stores.get(thread)
    if (store === undefined) throw new Error(`no records of ${thread}`)
    return store
  }
  const itemFor = (
    sessionId: string,
    eventId = MOVED,
    cameBy: CameBy = "session",
  ): CodexInboxItem => ({
    content: `envoy:\n  id: ${eventId}\n  message: The build is green.`,
    eventId,
    cameBy,
    cardIdentity: {
      sessionId,
      source: "agent",
      sessionMail: true,
      eventId,
      sender: "ses_peer",
      wordsDigest: digestOfWords("The build is green."),
    },
  })
  const plain = itemFor(LEFT)
  if (plain.cardIdentity === undefined) throw new Error("the card has no identity")
  const { cardIdentity } = plain
  const marked = await recordsOf(LEFT).prepareCard(cardIdentity, plain.content)
  if (marked.kind !== "found") throw new Error("the card got no mark")
  const item = { ...plain, content: marked.value }
  const before = codexSessionsBefore(directory)
  let isBroken = false
  let refusals = 0
  const takes = takesOf({
    stateDirectory: directory,
    command: () => ({ executable, codexHome: directory, env: {} }),
    of: (thread) => ({
      ...recordsOf(thread),
      async openInputs(...asked) {
        const [{ eventId }] = asked
        if (!isBroken || thread !== LEFT || eventId !== MOVED) {
          return await recordsOf(thread).openInputs(...asked)
        }
        refusals += 1
        return { kind: "unavailable", reason: "the record cannot be read" }
      },
    }),
    before,
    ...given,
  })
  return {
    directory,
    calls,
    item,
    recordsOf,
    leaves: (role?: string) => before.note(LEFT, HOOK_THREAD, (publish) => publish(), role),
    breaks: (): (() => void) => {
      isBroken = true
      return () => {
        isBroken = false
      }
    },
    refusals: () => refusals,
    inbox: codexInboxDirectory(directory, LEFT),
    rollout: rollouts[0],
    saves: async () => {
      const held = await recordsOf(LEFT).recordHeld(cardIdentity, item.content, LEFT, {
        pid: process.pid,
      })
      expect(held.kind).toBe("found")
    },
    async refusesLater() {
      const [began, refuse] = [join(directory, "began"), join(directory, "refuse")]
      executable = join(directory, "codex-full")
      const lines = [
        "#!/bin/sh",
        `: > '${began}'`,
        `while [ ! -e '${refuse}' ]; do sleep 0.02; done`,
        `echo '${QUEUE_FULL}' >&2`,
        "exit 1",
      ]
      await writeFile(executable, lines.join("\n"), { mode: 0o700 })
      const refused = takes.queue(LEFT, item).catch((error: unknown) => error)
      executable = reads
      await until("the add to run", () => existsSync(began))
      return { refused, refuse: () => writeFileSync(refuse, "") }
    },
    settleLeft: () => takes.settle(LEFT, item, settleAlone),
    settle: (help: SettleHelp = settleAlone, eventId = MOVED, cameBy?: CameBy) =>
      takes.settle(HOOK_THREAD, itemFor(HOOK_THREAD, eventId, cameBy), { ...help }),
    async close() {
      for (const rollout of rollouts) rollout.close()
      for (const store of stores.values()) await store.close()
    },
  }
}
type MovedSession = Awaited<ReturnType<typeof movedSession>>

const placesBefore: readonly (readonly [
  string,
  (moved: MovedSession) => Promise<void>,
  "given" | "stays",
])[] = [
  ["has it nowhere", async () => undefined, "given"],
  [
    "has it in its inbox",
    async ({ inbox, item }) => {
      await putInbox(inbox, item)
    },
    "given",
  ],
  [
    "has it in Codex's queue",
    async ({ calls, item, saves }) => {
      await saves()
      storeCall(calls, { id: "1", thread: LEFT, text: item.content })
    },
    "stays",
  ],
  [
    "showed it",
    async ({ item, rollout, saves }) => {
      await saves()
      rollout?.append(...inputRows(item.content))
    },
    "stays",
  ],
  [
    "showed it, and only its rollout still says so",
    async ({ item, rollout }) => {
      rollout?.append(hookContextRow(inboxContext([item])))
    },
    "stays",
  ],
]

test.each(placesBefore)(
  "after /new a message's copy for the next session, where the session before %s",
  async (_, places, expected) => {
    const moved = await movedSession()
    try {
      await places(moved)
      await moved.leaves()
      const settled = moved.settle()
      if (expected === "given") {
        expect(await settled).toEqual({ kind: "give", wasGiven: false })
      } else await expect(settled).rejects.toBeInstanceOf(HeldElsewhereError)
      expect(await waitingItems(moved.inbox)).toEqual([])
    } finally {
      await moved.close()
    }
  },
)

test("a Codex departure note covers mail Codex queued while the note was staged", async () => {
  const moved = await movedSession({}, memoryScratch())
  const before = codexSessionsBefore(moved.directory)
  try {
    await before.note(LEFT, HOOK_THREAD, async (publish) => {
      expect(await before.of(HOOK_THREAD)).toEqual([])
      const stagedAt = Date.now()
      await until(
        "the old session's queue record to have a later timestamp",
        () => Date.now() > stagedAt,
      )
      await moved.saves()
      storeCall(moved.calls, { id: "1", thread: LEFT, text: moved.item.content })
      publish()
    })
    await expect(moved.settle()).rejects.toBeInstanceOf(HeldElsewhereError)
  } finally {
    await moved.close()
  }
})

test("two Codex handoffs to the same thread keep both departure records", async () => {
  const moved = await movedSession({ beforeMaxMs: 20, lookAgainMs: 1 }, memoryScratch())
  const before = codexSessionsBefore(moved.directory)
  const other = codexSessionsBefore(moved.directory)
  const anotherThread = "01a2b5d3-56bd-7681-b489-339810d0ce50"
  try {
    await moved.saves()
    storeCall(moved.calls, { id: "1", thread: LEFT, text: moved.item.content })
    await other.note(anotherThread, HOOK_THREAD, async (publish) => {
      expect(await before.of(HOOK_THREAD)).toEqual([])
      await moved.leaves()
      expect((await before.of(HOOK_THREAD)).map(({ sessionId }) => sessionId)).toEqual([LEFT])
      publish()
    })

    const answer = await moved.settle().catch((error: unknown) => error)
    expect({
      sessions: (await before.of(HOOK_THREAD)).map(({ sessionId }) => sessionId),
      answer,
    }).toEqual({
      sessions: [anotherThread, LEFT],
      answer: expect.any(HeldElsewhereError),
    })
  } finally {
    await moved.close()
  }
})

test("a Codex departure cannot replace a note while its publisher holds the file lock", async () => {
  const directory = memoryScratch()
  const before = codexSessionsBefore(directory)
  const file = join(codexInboxDirectory(directory, HOOK_THREAD), "before.json")
  await withHostFileLock(file, async () => {
    await expect(before.note(LEFT, HOOK_THREAD, (publish) => publish())).rejects.toThrow(
      "could not lock",
    )
    expect(await before.of(HOOK_THREAD)).toEqual([])
  })
  await before.note(LEFT, HOOK_THREAD, (publish) => publish())
  expect(await before.of(HOOK_THREAD)).toEqual([{ sessionId: LEFT, leftAt: expect.any(Number) }])
})

class CloseHeldNats extends FakeNats {
  private readonly closeAllowed = Promise.withResolvers<void>()

  allowClose(): void {
    this.closeAllowed.resolve()
  }

  override async close(): Promise<void> {
    await this.closeAllowed.promise
    return super.close()
  }
}

async function interruptedDeparture(interrupt: "shutdown" | "connection close"): Promise<void> {
  const moved = await movedSession({}, memoryScratch())
  const { directory } = moved
  const handoff = sessionHandoffFile(directory, process.pid)
  const before = codexSessionsBefore(directory)
  const beganRead = Promise.withResolvers<void>()
  const releaseRead = Promise.withResolvers<void>()
  const first = new CloseHeldNats()
  const replacement = new FakeNats()
  const reopening = Promise.withResolvers<void>()
  const replacementGiven = Promise.withResolvers<void>()
  const replacementRegistered = Promise.withResolvers<void>()
  const sessions: ChannelSession[] = []
  onTestFinished(async () => {
    releaseRead.resolve()
    replacementGiven.resolve()
    first.allowClose()
    for (const session of sessions) await session.shutdown()
    await moved.close()
  })
  const readKeptFile = keptFile.readKeptFile
  const read = spyOn(keptFile, "readKeptFile").mockImplementation(async (file, parse) => {
    const contents = await readKeptFile(file, parse)
    if (file === join(moved.inbox, "before.json")) {
      beganRead.resolve()
      await releaseRead.promise
    }
    return contents
  })
  onTestFinished(() => read.mockRestore())
  const watched = handoffTrigger()
  const start = async (connection: FakeNats) => {
    const identity = new SessionIdentity(LEFT, "/tmp")
    const session = await startChannelSession(
      optionsWithRecords(identity, directory, {
        connection,
        handoffPid: process.pid,
        registrationSettleMs: 20,
        watchHandoff: watched.watchHandoff,
        reopen: async () => {
          reopening.resolve()
          await replacementGiven.promise
          return { connection: replacement }
        },
        client: recordingClient([], {
          subscribe: async ({ sessionID }) => {
            if (sessionID === LEFT && replacement.subscriptions.has(deliverSubject(LEFT))) {
              replacementRegistered.resolve()
            }
            return noInterest(sessionID)
          },
        }),
        hostRecords: {
          file: (sessionId) => codexHostRecordsFile(directory, sessionId),
          open: async ({ binding, listenerTopics }) => {
            const records = moved.recordsOf(binding.sessionId)
            const view = await takeOverCodexRecords({
              binding,
              records,
              stateDirectory: directory,
              listenerTopics,
            })
            return view.kind === "found"
              ? { kind: "found", value: { records, view: view.value } }
              : view
          },
          leaves: before.note,
        },
      }),
    )
    sessions.push(session)
    return { session, identity }
  }
  const expectMove = async (identity: SessionIdentity) => {
    await settledBeforeDeadline("the retrying heartbeat", watched.changed())
    expect(identity.id).toBe(HOOK_THREAD)
    expect((await before.of(HOOK_THREAD)).map(({ sessionId }) => sessionId)).toEqual([LEFT])
    await expect(moved.settle()).rejects.toBeInstanceOf(HeldElsewhereError)
  }
  await writeSessionHandoff(handoff, LEFT)
  await moved.saves()
  storeCall(moved.calls, { id: "1", thread: LEFT, text: moved.item.content })
  expect(await moved.settle()).toEqual({ kind: "give", wasGiven: false })

  const { session, identity } = await start(first)
  await settledBeforeDeadline("the initial heartbeat", watched.changed())
  await writeSessionHandoff(handoff, HOOK_THREAD)
  const handoffBeat = watched.changed()
  await settledBeforeDeadline("the Codex departure read", beganRead.promise)
  let stopped: Promise<void> | undefined
  if (interrupt === "shutdown") {
    stopped = session.shutdown()
  } else {
    await first.closeForGood(new Error("connection closed during the departure read"))
    await settledBeforeDeadline("the request to replace the connection", reopening.promise)
    replacementGiven.resolve()
    await until("the replacement connection taking the relay subscription", () =>
      replacement.subscriptions.has(deliverSubject(LEFT)),
    )
  }
  releaseRead.resolve()
  await settledBeforeDeadline("the interrupted heartbeat finishing", handoffBeat)
  first.allowClose()
  if (stopped !== undefined) {
    await settledBeforeDeadline("the shutdown, once its connection may close", stopped)
  }
  expect(identity.id).toBe(LEFT)
  const answer = await moved.settle().catch((error: unknown) => error)
  expect({ before: await before.of(HOOK_THREAD), answer }).toEqual({
    before: [],
    answer: { kind: "give", wasGiven: false },
  })
  if (interrupt === "shutdown") {
    const restarted = await start(new FakeNats())
    await expectMove(restarted.identity)
  } else {
    await settledBeforeDeadline(
      "the old id registered on the replacement",
      replacementRegistered.promise,
    )
    await expectMove(identity)
  }
}

test.each(["shutdown", "connection close"] as const)(
  "a Codex departure read interrupted by %s leaves no note that suppresses later mail",
  interruptedDeparture,
)

test.each([
  ["moved with the session", "team.keeper", "stays"],
  ["is another one than the session before held", "team.other", "given"],
  ["came to a session whose session before held none", undefined, "given"],
] as const)(
  "after /new a role's copy of what the session before showed, where the role %s",
  async (_, heldBefore, expected) => {
    const moved = await movedSession()
    try {
      await moved.saves()
      moved.rollout?.append(...inputRows(moved.item.content))
      await moved.leaves(heldBefore)
      const by = { roleTopic: `${ROLE_TOPIC_PREFIX}team.keeper` }
      const settled = moved.settle(settleAlone, MOVED, by)
      if (expected === "given") {
        expect(await settled).toEqual({ kind: "give", wasGiven: false })
      } else await expect(settled).rejects.toBeInstanceOf(HeldElsewhereError)
    } finally {
      await moved.close()
    }
  },
)

test("after /new a message that Codex refuses for the session before goes to the next session", async () => {
  const moved = await movedSession()
  try {
    const { refused, refuse } = await moved.refusesLater()
    await moved.leaves()
    const waits = Promise.withResolvers<void>()
    const settled = moved.settle({ ...settleAlone, waits: waits.resolve })
    await Promise.race([waits.promise, settled])
    refuse()
    expect(await refused).toBeInstanceOf(CodexQueueRefusedError)
    expect(await settled).toEqual({ kind: "give", wasGiven: false })
  } finally {
    await moved.close()
  }
})

test("a session before whose records do not answer holds messages for a limited time, and one look each after that", async () => {
  const warnings: string[] = []
  const moved = await movedSession({
    warn: (text) => warnings.push(text),
    lookAgainMs: 1,
    beforeMaxMs: 20,
  })
  try {
    await moved.saves()
    storeCall(moved.calls, { id: "1", thread: LEFT, text: moved.item.content })
    await moved.leaves()
    const answers = moved.breaks()
    const given = settledBeforeDeadline("the message to be given", moved.settle())
    expect(await given).toEqual({ kind: "give", wasGiven: false })
    const looks = moved.refusals()
    expect(looks).toBeGreaterThan(1)
    expect(await moved.settle()).toEqual({ kind: "give", wasGiven: false })
    expect(moved.refusals()).toBe(looks + 1)
    expect(warnings).toEqual([expect.stringContaining(LEFT)])
    answers()
    await expect(moved.settle()).rejects.toBeInstanceOf(HeldElsewhereError)
  } finally {
    await moved.close()
  }
})

test("a message whose place in the session before cannot be read shows within the limit while other mail is read there", async () => {
  const moved = await movedSession({ lookAgainMs: 1, lookAgainMaxMs: 4, beforeMaxMs: 200 })
  let isOver = false
  try {
    await moved.leaves()
    moved.breaks()
    const given = settledBeforeDeadline("the message to be given", moved.settle())
    const others = (async () => {
      while (!isOver) await moved.settle(settleAlone, "evt-other")
    })()
    try {
      expect(await given).toEqual({ kind: "give", wasGiven: false })
    } finally {
      isOver = true
      await others
    }
  } finally {
    await moved.close()
  }
})

test("once the session before says that it has a message, a later failed read there starts the limit again", async () => {
  const warnings: string[] = []
  const moved = await movedSession({
    lookAgainMs: 1,
    lookAgainMaxMs: 4,
    warn: (text) => warnings.push(text),
  })
  try {
    await moved.saves()
    moved.rollout?.append(...inputRows(moved.item.content))
    await moved.leaves()
    for (const waits of [1, 2]) {
      const answers = moved.breaks()
      const seen = moved.refusals()
      const settled = moved.settle().catch((error: unknown) => error)
      await until("a refused read", () => moved.refusals() > seen)
      answers()
      expect(await settledBeforeDeadline("the message", settled)).toBeInstanceOf(HeldElsewhereError)
      expect(warnings).toHaveLength(waits)
    }
  } finally {
    await moved.close()
  }
})

test("a message that waits for a copy which this plugin still holds for the session before lets later ones pass", async () => {
  const moved = await movedSession()
  try {
    const entry = await putInbox(moved.inbox, moved.item)
    await moved.leaves()
    const passes = Promise.withResolvers<void>()
    const end = Promise.withResolvers<"free">()
    const settled = moved.settle({
      ...settleAlone,
      waits: passes.resolve,
      isOwned: async (held) => held.entry === entry,
      endOf: (held) => (held.entry === entry ? end.promise : undefined),
    })
    await settledBeforeDeadline("later ones to pass", Promise.race([passes.promise, settled]))
    expect(await withdrawWaiting(moved.inbox, entry)).toBe(true)
    end.resolve("free")
    expect(await settled).toEqual({ kind: "give", wasGiven: false })
  } finally {
    await moved.close()
  }
})

test("while a place of the session itself cannot be read, a message waits, lets later ones pass after its longest pause, and is told as an outage", async () => {
  const told: string[] = []
  let passedAfter: number | undefined
  const moved = await movedSession({
    lookAgainMs: 1,
    lookAgainMaxMs: 4,
    outageOf: () => ({
      waits: () => told.push("waits"),
      refused: () => told.push("refused"),
      answered: () => told.push("answered"),
    }),
  })
  const waiting = join(codexInboxDirectory(moved.directory, HOOK_THREAD), "waiting")
  try {
    await mkdir(dirname(waiting), { recursive: true })
    symlinkSync(waiting, waiting)
    const passes = Promise.withResolvers<void>()
    const settled = moved.settle({
      ...settleAlone,
      waits: () => {
        passedAfter ??= told.filter((each) => each === "refused").length
        passes.resolve()
      },
    })
    await settledBeforeDeadline("later ones to pass", Promise.race([passes.promise, settled]))
    expect(passedAfter).toBe(3)
    expect(told).not.toContain("answered")
    rmSync(waiting)
    expect(await settled).toEqual({ kind: "give", wasGiven: false })
    expect(told.filter((each) => each !== "refused")).toEqual(["waits", "answered"])
  } finally {
    await moved.close()
  }
})

test("a message that is given back before its place could be read ends no outage, and the place that can be read again does", async () => {
  const told: string[] = []
  const moved = await movedSession({
    lookAgainMs: 1,
    lookAgainMaxMs: 4,
    outageOf: () => ({
      waits: () => undefined,
      refused: () => undefined,
      answered: () => told.push("answered"),
    }),
  })
  const waiting = join(codexInboxDirectory(moved.directory, HOOK_THREAD), "waiting")
  try {
    await mkdir(dirname(waiting), { recursive: true })
    symlinkSync(waiting, waiting)
    const left = new Error("the session was left")
    const givenBack = moved.settle({
      ...settleAlone,
      waits: () => {
        throw left
      },
    })
    expect(await givenBack.catch((error: unknown) => error)).toBe(left)
    expect(told).toEqual([])
    rmSync(waiting)
    await until("the end of the outage", () => told.length > 0)
    expect(told).toEqual(["answered"])
  } finally {
    await moved.close()
  }
})

test("an outage is over for the session whose place can be read again, while another session's place cannot", async () => {
  const refused = new Set<string>()
  const answered: string[] = []
  const moved = await movedSession({
    lookAgainMs: 1,
    lookAgainMaxMs: 4,
    outageOf: (thread) => ({
      waits: () => undefined,
      refused: () => refused.add(thread),
      answered: () => answered.push(thread),
    }),
  })
  const waitingOf = (thread: string): string =>
    join(codexInboxDirectory(moved.directory, thread), "waiting")
  try {
    for (const waiting of [LEFT, HOOK_THREAD].map(waitingOf)) {
      await mkdir(dirname(waiting), { recursive: true })
      symlinkSync(waiting, waiting)
    }
    const settled = { left: moved.settleLeft(), own: moved.settle() }
    await until("both places to be refused", () => refused.size === 2)
    rmSync(waitingOf(HOOK_THREAD))
    await settled.own
    expect(answered).toEqual([HOOK_THREAD])
    rmSync(waitingOf(LEFT))
    await settled.left
    expect(answered).toEqual([HOOK_THREAD, LEFT])
  } finally {
    await moved.close()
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

test.each([
  [
    "after staging includes an ancestor added to the source history",
    async () => {
      const directory = memoryScratch()
      const before = codexSessionsBefore(directory)
      const ancestor = "01a2b5d3-56bd-7681-b489-339810d0ce50"
      const publishedAt = await before.note(LEFT, HOOK_THREAD, async (publish) => {
        expect(await before.of(LEFT)).toEqual([])
        expect(await before.of(HOOK_THREAD)).toEqual([])
        await before.note(ancestor, LEFT, (publishAncestor) => publishAncestor())
        const at = Date.now() + 1
        const clock = spyOn(Date, "now").mockReturnValue(at)
        try {
          publish()
        } finally {
          clock.mockRestore()
        }
        return at
      })
      expect(await before.of(HOOK_THREAD)).toEqual([
        { sessionId: LEFT, leftAt: publishedAt },
        { sessionId: ancestor, leftAt: expect.any(Number) },
      ])
    },
  ],
  [
    "across two moves keeps the later cutoff at the first occurrence of each ancestor",
    async () => {
      const directory = memoryScratch()
      const before = codexSessionsBefore(directory)
      const middle = "01a2b5d3-56bd-7681-b489-339810d0ce50"
      const shared = "01a2b5d3-56bd-7681-b489-339810d0ce51"
      const sourceOnly = "01a2b5d3-56bd-7681-b489-339810d0ce52"
      const destinationOnly = "01a2b5d3-56bd-7681-b489-339810d0ce53"
      const alsoShared = "01a2b5d3-56bd-7681-b489-339810d0ce54"
      const now = Date.now()
      const earlier = { sessionId: shared, leftAt: now - 400 }
      const later = { sessionId: shared, leftAt: now - 300 }
      const from = { sessionId: sourceOnly, leftAt: now - 100 }
      const onto = { sessionId: destinationOnly, leftAt: now - 200 }
      const newerSource = { sessionId: alsoShared, leftAt: now - 150 }
      const olderDestination = { sessionId: alsoShared, leftAt: now - 500 }
      const source = codexInboxDirectory(directory, LEFT)
      const destination = codexInboxDirectory(directory, HOOK_THREAD)
      await mkdir(source, { recursive: true })
      await mkdir(destination, { recursive: true })
      await writeFile(join(source, "before.json"), JSON.stringify([earlier, from, newerSource]))
      await writeFile(
        join(destination, "before.json"),
        JSON.stringify([onto, later, olderDestination]),
      )

      await before.note(LEFT, middle, (publish) => publish())
      await before.note(middle, HOOK_THREAD, (publish) => publish())

      expect(await before.of(HOOK_THREAD)).toEqual([
        { sessionId: middle, leftAt: expect.any(Number) },
        { sessionId: LEFT, leftAt: expect.any(Number) },
        later,
        from,
        newerSource,
        onto,
      ])
    },
  ],
] as const)("N9 a Codex departure published %s", async (_, run) => run())

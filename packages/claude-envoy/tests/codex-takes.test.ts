import { expect, jest, spyOn, test } from "bun:test"
import { existsSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { digestOfWords } from "@legion/envoy-client/host/identity"
import { createStoreHold } from "@legion/envoy-client/host/record-delivery"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled as settledBeforeDeadline, until } from "@legion/test-fixtures/wait"
import type { CameBy } from "../src/came-by-move"
import { type CodexCommand, CodexQueueRefusedError } from "../src/codex/codex-cli"
import type { SettleHelp } from "../src/codex/codex-delivery"
import { codexHostRecordsFile, createCodexHostRecords } from "../src/codex/codex-host-records"
import {
  type CodexInboxItem,
  HOOK_CONTEXT_MAX_BYTES,
  codexInboxDirectory,
  inboxContext,
  inboxDeliveries,
  putInbox,
  takenBy,
  takeInbox,
  waitingItems,
  withdrawWaiting,
} from "../src/codex/codex-inbox"
import { uuidV7Time } from "../src/codex/codex-run-claims"
import { codexSessionsBefore } from "../src/codex/codex-sessions-before"
import type { CodexTakeOptions } from "../src/codex/codex-takes"
import { transcriptReader } from "../src/codex/codex-transcript"
import { HeldElsewhereError } from "../src/held-elsewhere"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import { StartupDeferral } from "../src/startup-deferral"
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
      silentMs: hold.silentMs,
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

async function movedSession(given: Partial<CodexTakeOptions> = {}) {
  const directory = scratch()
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
    leaves: (role?: string) => before.note(LEFT, HOOK_THREAD, role),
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

function runHook(
  directory: string,
  hookEvent: string,
): { readonly child: ReturnType<typeof Bun.spawn>; readonly output: Promise<string>; readonly errors: Promise<string> } {
  const child = Bun.spawn(
    [process.execPath, resolve(import.meta.dir, "../hooks/codex-tool-hook.ts")],
    {
      env: { PATH: process.env["PATH"] ?? "", PLUGIN_DATA: directory, ...NO_TRANSPILER_CACHE },
      stdin: new TextEncoder().encode(
        JSON.stringify({
          session_id: HOOK_THREAD,
          hook_event_name: hookEvent,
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
  return { child, output: new Response(child.stdout).text(), errors: new Response(child.stderr).text() }
}

test("UserPromptSubmit takes only the shell report, skipping plain, dispatch and generic status", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, HOOK_THREAD)
  const plain = await putInbox(inbox, { content: "ordinary delivery" })
  const dispatch = await putInbox(inbox, {
    content: "dispatch body",
    dispatchMessageId: "msg-1",
    take: { sessionId: HOOK_THREAD, messageId: "msg-1" },
  })
  const generic = await putInbox(inbox, { content: "relay lost", status: true })
  const shell = await putInbox(inbox, { content: "shell ran: exit 0", status: true, shell: true })
  const { child, output, errors } = runHook(directory, "UserPromptSubmit")
  try {
    expect(await child.exited).toBe(0)
    const printed = JSON.parse(await output)
    expect(printed.hookSpecificOutput.additionalContext).toContain("shell ran: exit 0")
    expect(printed.hookSpecificOutput.additionalContext).not.toContain("ordinary delivery")
    expect(printed.hookSpecificOutput.additionalContext).not.toContain("dispatch body")
    expect(printed.hookSpecificOutput.additionalContext).not.toContain("relay lost")
    expect(await takenBy(inbox, plain)).toBeUndefined()
    expect(await takenBy(inbox, dispatch)).toBeUndefined()
    expect(await takenBy(inbox, generic)).toBeUndefined()
    expect(await takenBy(inbox, shell)).toBe("hook")
  } finally {
    child.kill()
    await child.exited
    await output
    await errors
  }
})

test("UserPromptSubmit reaches the shell item past an oversized ordinary item", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, HOOK_THREAD)
  const big = await putInbox(inbox, { content: "x".repeat(9_000) })
  const shell = await putInbox(inbox, { content: "shell ran: exit 0", status: true, shell: true })
  const { child, output, errors } = runHook(directory, "UserPromptSubmit")
  try {
    expect(await child.exited).toBe(0)
    const printed = JSON.parse(await output)
    expect(printed.hookSpecificOutput.additionalContext).toContain("shell ran: exit 0")
    expect(printed.hookSpecificOutput.additionalContext).not.toContain("x".repeat(100))
    expect(await takenBy(inbox, big)).toBeUndefined()
    expect(await takenBy(inbox, shell)).toBe("hook")
  } finally {
    child.kill()
    await child.exited
    await output
    await errors
  }
})

test("PostToolUse takes plain, generic status and shell items without a managed parent", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, HOOK_THREAD)
  const plain = await putInbox(inbox, { content: "ordinary delivery" })
  const generic = await putInbox(inbox, { content: "relay lost", status: true })
  const shell = await putInbox(inbox, { content: "shell ran: exit 0", status: true, shell: true })
  const { child, output, errors } = runHook(directory, "PostToolUse")
  try {
    expect(await child.exited).toBe(0)
    const printed = JSON.parse(await output)
    expect(printed.hookSpecificOutput.additionalContext).toContain("ordinary delivery")
    expect(printed.hookSpecificOutput.additionalContext).toContain("relay lost")
    expect(printed.hookSpecificOutput.additionalContext).toContain("shell ran: exit 0")
    expect(await takenBy(inbox, plain)).toBe("hook")
    expect(await takenBy(inbox, generic)).toBe("hook")
    expect(await takenBy(inbox, shell)).toBe("hook")
  } finally {
    child.kill()
    await child.exited
    await output
    await errors
  }
})

test("takeInbox with fitting pair calls prepareTake for both and returns both", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, "ses-take-pair")
  const first = await putInbox(inbox, { content: "fits" })
  const second = await putInbox(inbox, { content: "also fits" })
  const prepared: string[] = []
  let releaseCalls = 0
  const taken = await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES, async (name) => {
    prepared.push(name)
    return async () => { releaseCalls += 1 }
  })
  expect(prepared).toEqual([first, second])
  expect(taken.map(({ item }) => item.content)).toEqual(["fits", "also fits"])
  expect(await takenBy(inbox, first)).toBe("hook")
  expect(await takenBy(inbox, second)).toBe("hook")
  expect(releaseCalls).toBe(0)
  expect(inboxContext(taken.map(({ item }) => item))).toContain("fits")
})

test("takeInbox with fitting then oversized prepares only the first and retains its output", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, "ses-take-oversize")
  const first = await putInbox(inbox, { content: "small enough" })
  const second = await putInbox(inbox, { content: "x".repeat(HOOK_CONTEXT_MAX_BYTES) })
  const prepared: string[] = []
  let releaseCalls = 0
  const taken = await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES, async (name) => {
    prepared.push(name)
    return async () => { releaseCalls += 1 }
  })
  expect(prepared).toEqual([first])
  expect(taken.map(({ item }) => item.content)).toEqual(["small enough"])
  expect(await takenBy(inbox, first)).toBe("hook")
  expect(await takenBy(inbox, second)).toBeUndefined()
  expect(releaseCalls).toBe(0)
  expect(inboxContext(taken.map(({ item }) => item))).toContain("small enough")
})

test("takeInbox with eligible filter skips ineligible items including generic status without preparing them", async () => {
  const directory = scratch()
  const inbox = codexInboxDirectory(directory, "ses-take-eligible")
  const plain = await putInbox(inbox, { content: "not eligible" })
  const generic = await putInbox(inbox, { content: "relay lost", status: true })
  const shell = await putInbox(inbox, { content: "is eligible", status: true, shell: true })
  const prepared: string[] = []
  let releaseCalls = 0
  const taken = await takeInbox(
    inbox,
    "hook",
    HOOK_CONTEXT_MAX_BYTES,
    async (name) => {
      prepared.push(name)
      return async () => { releaseCalls += 1 }
    },
    (item) => item.shell === true,
  )
  expect(prepared).toEqual([shell])
  expect(taken.map(({ item }) => item.content)).toEqual(["is eligible"])
  expect(await takenBy(inbox, plain)).toBeUndefined()
  expect(await takenBy(inbox, generic)).toBeUndefined()
  expect(await takenBy(inbox, shell)).toBe("hook")
  expect(releaseCalls).toBe(0)
  expect(inboxContext(taken.map(({ item }) => item))).toContain("is eligible")
})

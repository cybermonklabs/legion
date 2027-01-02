import { expect, spyOn, test } from "bun:test"
import {
  existsSync,
  mkdirSync,
  readdirSync,
  renameSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs"
import { readdir } from "node:fs/promises"
import { join } from "node:path"
import {
  digestOfWords,
  type HandledIdentity,
  MAY_BE_A_REPEAT,
} from "@legion/envoy-client/host/identity"
import type { Unavailable } from "@legion/envoy-client/host/records"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { CodexQueueRefusedError } from "../src/codex/codex-cli"
import { type CodexHostRecords, createCodexHostRecords } from "../src/codex/codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  inboxDeliveries,
  noteHookFinished,
  noteHookTake,
  putInbox,
  readWaiting,
  recordQueued,
  retryHookTake,
  sentRuns,
  takeInbox,
} from "../src/codex/codex-inbox"
import { RUN_SAVE_MAX_MS } from "../src/codex/codex-run-claims"
import { codexCardNotifier } from "../src/codex/codex-server"
import { type CodexTakes, codexAdds } from "../src/codex/codex-takes"
import { hostFileSteps } from "../src/host-file-records"
import { codexRoleBindingPath } from "../src/legion/codex-role-binding"
import { blockedPaths } from "./blocked-paths"
import { codexDelivery, settleAlone, takesOf } from "./codex-delivery-options"
import { QUEUE_FULL, queueAppServer, queuedCalls } from "./codex-queue-standin"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  toolCallRow,
  turnEnded,
  turnStarted,
  writeRollout,
} from "./codex-record-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-queue-records")
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const binding = { sessionId: THREAD, journalId: THREAD }
const openConversation = codexConversations()

function person(id: string): CodexInboxItem & { readonly identity: HandledIdentity } {
  return {
    content: `${id} message`,
    dispatchMessageId: id,
    dispatchAttempt: 1,
    identity: {
      sessionId: THREAD,
      source: "dispatch",
      person: {
        resource: "comment",
        direct: true,
        id,
        target: `session:${THREAD}`,
        mode: "steer",
        attempt: 1,
      },
    },
  }
}

function card(eventId: string): CodexInboxItem & { readonly cardIdentity: HandledIdentity } {
  const content = `envoy:\n  id: ${eventId}\n  from: ses_peer\n  message: ${eventId}`
  return {
    content,
    eventId,
    cardIdentity: {
      sessionId: THREAD,
      source: "agent",
      sessionMail: true,
      eventId,
      sender: "ses_peer",
      wordsDigest: digestOfWords(content),
    },
  }
}

function fixture(older = false) {
  const home = scratch()
  const calls = join(home, "calls")
  mkdirSync(calls)
  const executable = join(home, "codex")
  writeFileSync(
    executable,
    `#!/bin/sh\n${queueAppServer(calls)}\ncall='${calls}'/$$\nmkdir "$call"\nprintf '%s\\0' "$@" > "$call/args"\n`,
    { mode: 0o700 },
  )
  const command = { executable, codexHome: home, env: { ...NO_TRANSPILER_CACHE } }
  const rollout = writeRollout(home, { thread: THREAD, made: 1 })
  const records = createCodexHostRecords({
    binding,
    codexHome: home,
    stateDirectory: home,
    steps: hostFileSteps(),
    ...(older ? { now: () => Date.now() - 60_000 } : {}),
  })
  const stopping = new AbortController()
  const takes = (
    store: CodexHostRecords = records,
    warn: (text: string) => void = () => undefined,
    used = command,
  ) =>
    takesOf({
      stateDirectory: home,
      command: () => used,
      warn,
      of: () => store,
      signal: stopping.signal,
    })
  return {
    home,
    calls,
    command,
    rollout,
    records,
    stopping,
    takes,
    inbox: codexInboxDirectory(home, THREAD),
    async close() {
      stopping.abort()
      rollout.close()
      await records.close()
    },
  }
}

const deliveryOf = (f: ReturnType<typeof fixture>, takes: CodexTakes) =>
  codexDelivery({
    sessionId: () => THREAD,
    inboxDirectory: () => f.inbox,
    settle: takes.settle,
    entry: takes.entry,
    queue: (item) => takes.queue(THREAD, item),
  })

async function accept(
  records: CodexHostRecords,
  items: readonly { readonly identity: HandledIdentity }[],
) {
  expect(
    (
      await records.append(
        binding,
        items.map(({ identity }) => ({
          format: 1 as const,
          required: true,
          ...binding,
          id: crypto.randomUUID(),
          recordedAt: Date.now(),
          kind: "acceptance-attempt" as const,
          payload: { identity, acceptedAt: Date.now() },
        })),
      )
    ).kind,
  ).toBe("committed")
}

test.each(["empty", "unreadable"] as const)(
  "recovered A stays before B while its queue is %s",
  async (queue) => {
    const f = fixture(true)
    const first = card("A")
    const second = card("B")
    const unread = Promise.withResolvers<void>()
    if (queue === "unreadable") writeFileSync(`${f.calls}.broken`, "")
    const takes = f.takes(f.records, () => unread.resolve())
    const delivery = deliveryOf(f, takes)
    try {
      expect(
        (
          await f.records.recordHeld(first.cardIdentity, first.content, THREAD, {
            pid: process.pid,
          })
        ).kind,
      ).toBe("found")
      const pending = Promise.all([delivery.deliver(first), delivery.deliver(second)])
      if (queue === "unreadable") {
        await unread.promise
        rmSync(`${f.calls}.broken`)
      }
      await pending
      expect(queuedCalls(f.calls).map(({ text }) => text)).toEqual([
        `${first.content}\n${MAY_BE_A_REPEAT}`,
        second.content,
      ])
    } finally {
      f.stopping.abort()
      await delivery.stop()
      await f.close()
    }
  },
)

test("a recovered input seen in Codex's queue releases B before A's row arrives", async () => {
  const f = fixture()
  const first = person("first")
  const second = person("second")
  const takes = f.takes()
  const delivery = deliveryOf(f, takes)
  let earlier: Promise<void> | undefined
  try {
    await accept(f.records, [first, second])
    await takes.queue(THREAD, first)
    earlier = delivery.deliver(first)
    earlier.catch(() => undefined)
    await delivery.deliver(second)
    expect(queuedCalls(f.calls).map(({ text }) => text)).toEqual([first.content, second.content])
    const at = Date.now()
    f.rollout.append(...inputRows(first.content, Bun.randomUUIDv7("hex", at), at))
    await earlier
  } finally {
    f.stopping.abort()
    await Promise.allSettled(earlier === undefined ? [] : [earlier])
    await delivery.stop()
    await f.close()
  }
})

test.each(["held", "run", "history"] as const)(
  "a %s save taking over 30 seconds leaves both queue attributions current",
  async (slow) => {
    const f = fixture()
    const item = person("first")
    const wall = Date.now.bind(Date)
    let ahead = 0
    const isHistorySlow = (): boolean => slow === "history" && existsSync(join(f.inbox, "sent"))
    const clock = spyOn(Date, "now").mockImplementation(
      () => wall() + ahead + (isHistorySlow() ? 31_001 : 0),
    )
    const delayed: CodexHostRecords = {
      ...f.records,
      async recordHeld(...args) {
        if (slow === "held") ahead = 31_001
        return f.records.recordHeld(...args)
      },
      async recordRun(...args) {
        if (slow === "run") ahead = 31_001
        return f.records.recordRun(...args)
      },
    }
    try {
      await accept(f.records, [item])
      await f.takes(delayed).queue(THREAD, item)
      const at = Date.now()
      const clientId = Bun.randomUUIDv7("hex", at)
      f.rollout.append(...inputRows(item.content, clientId, at))
      expect((await f.records.findRow(binding, item.identity)).kind).toBe("found")
      expect(inboxDeliveries(f.inbox).queued(item.content, clientId)).toEqual({
        dispatchMessageId: "first",
      })
      expect(inboxDeliveries(f.inbox).queued("unlisted words", clientId)).toBeUndefined()
    } finally {
      clock.mockRestore()
      await f.close()
    }
  },
)

test.each(["held", "run", "outcome"] as const)(
  "a refusal leaves no open run where the store kept its %s record and the answer was lost",
  async (lost) => {
    const f = fixture()
    const item = person("first")
    const losing = new Set<string>([lost])
    const answer = <Answer>(record: string, saved: Answer): Answer | Unavailable =>
      losing.delete(record) ? { kind: "unavailable", reason: "the answer was lost" } : saved
    const records: CodexHostRecords = {
      ...f.records,
      recordHeld: async (...args) => answer("held", await f.records.recordHeld(...args)),
      recordRun: async (...args) => answer("run", await f.records.recordRun(...args)),
      recordRunOutcome: async (...args) =>
        answer("outcome", await f.records.recordRunOutcome(...args)),
    }
    const executable = join(f.home, "full-codex")
    writeFileSync(executable, `#!/bin/sh\necho '${QUEUE_FULL}' >&2\nexit 1\n`, { mode: 0o700 })
    try {
      await accept(f.records, [item])
      const refused = f.takes(records, undefined, { ...f.command, executable }).queue(THREAD, item)
      await expect(refused).rejects.toThrow(CodexQueueRefusedError)
      expect([...losing]).toEqual([])
      const read = await f.records.read(binding)
      if (read.kind !== "found") throw new Error("the records were not read")
      const saved = read.value.records.flatMap(({ record }) => {
        if (record?.kind === "queued-input") return ["held"]
        if (record?.kind !== "person-row" || !("attribution" in record.payload)) return []
        return [record.payload.attribution.queueOutcome]
      })
      expect(saved).toEqual(["not-known", "held", "refused"])

      const at = Date.now()
      f.rollout.append(...inputRows(item.content, Bun.randomUUIDv7("hex", at), at))
      expect((await f.records.findRow(binding, item.identity)).kind).toBe("absent")
    } finally {
      await f.close()
    }
  },
)

test.each(["Codex refuses it", "its delivery stops in the next save"] as const)(
  "where a hand-over's save takes 10 seconds and %s, the message is given again at once, as a new one",
  async (end) => {
    const f = fixture()
    const item = card("first")
    const executable = join(f.home, "full-codex")
    writeFileSync(executable, `#!/bin/sh\necho '${QUEUE_FULL}' >&2\nexit 1\n`, { mode: 0o700 })
    const wall = Date.now.bind(Date)
    let ahead = 0
    const clock = spyOn(Date, "now").mockImplementation(() => wall() + ahead)
    const stopping = new AbortController()
    const adds = codexAdds()
    let saves = 0
    let meanwhile: unknown
    const takes = (used: typeof f.command, signal: AbortSignal) =>
      takesOf({
        stateDirectory: f.home,
        adds,
        command: () => used,
        of: () => ({
          ...f.records,
          async recordHeld(...args) {
            if (saves === 1) meanwhile = await nextAnswer()
            const saved = await f.records.recordHeld(...args)
            saves += 1
            if (saves === 1) ahead = RUN_SAVE_MAX_MS
            else if (end === "its delivery stops in the next save") stopping.abort()
            return saved
          },
        }),
        signal,
      })
    const nextAnswer = async (): Promise<unknown> => {
      const waits = Promise.withResolvers<"waits for a run">()
      const settled = takes(f.command, f.stopping.signal).settle(THREAD, item, {
        ...settleAlone,
        waits: () => waits.resolve("waits for a run"),
      })
      settled.catch(() => undefined)
      return await Promise.race([settled, waits.promise])
    }
    try {
      const handedOver = takes({ ...f.command, executable }, stopping.signal).queue(THREAD, item)
      const [{ status }] = await Promise.allSettled([handedOver])
      expect({ status, saves, meanwhile }).toEqual({
        status: "rejected",
        saves: 2,
        meanwhile: "waits for a run",
      })
      expect(await nextAnswer()).toEqual({ kind: "give", wasGiven: false })
    } finally {
      clock.mockRestore()
      await f.close()
    }
  },
)

test("a failed inbox run cache starts no Codex command", async () => {
  const f = fixture()
  const item = person("first")
  try {
    await accept(f.records, [item])
    mkdirSync(f.inbox, { recursive: true })
    writeFileSync(join(f.inbox, "sent"), "not a directory")
    await expect(f.takes().queue(THREAD, item)).rejects.toThrow()
    expect(queuedCalls(f.calls)).toEqual([])
  } finally {
    await f.close()
  }
})

test("a denied hook index gives every item back through the taker's own way", async () => {
  const directory = join(scratch(), "inbox")
  const names = [
    await putInbox(directory, person("first")),
    await putInbox(directory, person("second")),
  ]
  writeFileSync(join(directory, "contexts"), "not a directory")
  const released: string[] = []
  await expect(
    takeInbox(directory, "hook", HOOK_CONTEXT_MAX_BYTES, undefined, async (name) => {
      retryHookTake(directory, name)
      released.push(name)
    }),
  ).rejects.toThrow()
  expect((await readdir(join(directory, "waiting"))).sort()).toEqual(names)
  expect(await readdir(join(directory, "taken"))).toEqual([])
  expect(released.sort()).toEqual(names)
  rmSync(join(directory, "contexts"))
  expect((await takeInbox(directory, "hook")).map(({ name }) => name)).toEqual(names)
  expect(await takeInbox(directory, "hook")).toEqual([])
})

test("an item that a hook gives back leaves no note of that hook's end", async () => {
  const directory = join(scratch(), "inbox")
  const name = await putInbox(directory, person("first"))
  const ran = { pid: process.pid, started: "now" }
  await noteHookTake(directory, name, {
    id: "hook",
    hook: ran,
    codex: ran,
    turnId: "turn",
    toolUseId: null,
  })
  await takeInbox(directory, "hook")
  await noteHookFinished(directory, "hook")
  retryHookTake(directory, name)
  expect(await readdir(join(directory, "finished"))).toEqual([])
  expect(await readdir(join(directory, "waiting"))).toEqual([name])
})

test.each([false, true])(
  "a denied index prints no context and retries once with managed parent %s",
  async (managed) => {
    const f = fixture()
    const items = [person("first"), person("second")]
    const marker = join(f.home, "thread.json")
    const hook = join(import.meta.dir, "../hooks/codex-tool-hook.ts")
    writeFileSync(marker, JSON.stringify({ threadId: THREAD, transcriptPath: f.rollout.path }), {
      mode: 0o600,
    })
    writeFileSync(
      codexRoleBindingPath(marker),
      JSON.stringify({ threadId: THREAD, claimToken: "fixture-index-claim" }),
      { mode: 0o600 },
    )
    const runHook = async () => {
      const child = Bun.spawn([process.execPath, hook], {
        env: {
          ...NO_TRANSPILER_CACHE,
          PATH: process.env["PATH"] ?? "",
          PLUGIN_DATA: f.home,
          ...(managed
            ? { CODEX_HOME: f.home, LEGION_CODEX_THREAD_FILE: marker, LEGION_GENERATION: "1" }
            : {}),
        },
        stdin: new TextEncoder().encode(
          JSON.stringify({
            session_id: THREAD,
            transcript_path: f.rollout.path,
            turn_id: "fixture-turn",
          }),
        ),
        stdout: "pipe",
        stderr: "pipe",
      })
      const [stdout, stderr, exit] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ])
      expect(exit).toBe(0)
      return { stdout, stderr }
    }
    try {
      await accept(f.records, items)
      const names = []
      for (const item of items)
        names.push(
          await putInbox(f.inbox, {
            ...item,
            take: { sessionId: THREAD, messageId: item.dispatchMessageId ?? "" },
          }),
        )
      writeFileSync(join(f.inbox, "contexts"), "not a directory")
      const failed = await runHook()
      expect(failed.stdout).toBe("")
      expect(failed.stderr).toContain("context's record was not kept")
      expect((await readdir(join(f.inbox, "waiting"))).sort()).toEqual(names)
      expect(await readdir(join(f.inbox, "taken"))).toEqual([])
      for (const item of items)
        expect((await f.records.findRow(binding, item.identity)).kind).toBe("absent")
      rmSync(join(f.inbox, "contexts"))
      const retried = await runHook()
      expect(retried.stderr).toBe("")
      const context = JSON.parse(retried.stdout).hookSpecificOutput.additionalContext
      expect(context).toBe(inboxContext(items))
      f.rollout.append(hookContextRow(context))
      for (const item of items)
        expect((await f.records.findRow(binding, item.identity)).kind).toBe("found")
      expect((await runHook()).stdout).toBe("")
    } finally {
      await f.close()
    }
  },
)

test.each(["dropped", "saved"] as const)(
  "a %s hook context is settled by its exact row rather than its rename",
  async (outcome) => {
    const f = fixture()
    const item = person("first")
    const takes = f.takes()
    const delivery = deliveryOf(f, takes)
    let done = false
    let pending: Promise<void> | undefined
    try {
      await accept(f.records, [item])
      f.rollout.append(turnStarted)
      delivery.turnStarted()
      pending = delivery.deliver(item).then(() => {
        done = true
      })
      pending.catch(() => undefined)
      await until(
        "the message waiting for its hook",
        () =>
          existsSync(join(f.inbox, "waiting")) &&
          readdirSync(join(f.inbox, "waiting")).length === 1,
      )
      const [taken] = await takeInbox(f.inbox, "hook")
      if (taken === undefined) throw new Error("the hook took nothing")
      await delivery.sessionResumed()
      expect(done).toBe(false)
      const held = { inbox: f.inbox, entry: taken.name, thread: THREAD, item }
      expect(await takes.entry(held, THREAD)).toBe("wait")
      if (outcome === "saved") f.rollout.append(hookContextRow(inboxContext([item])))
      f.rollout.append(turnEnded)
      await delivery.turnEnded()
      await pending
      expect(queuedCalls(f.calls).map(({ text }) => text)).toEqual(
        outcome === "saved" ? [] : [`${item.content}\n${MAY_BE_A_REPEAT}`],
      )
      await delivery.turnEnded()
      expect(queuedCalls(f.calls)).toHaveLength(outcome === "saved" ? 0 : 1)
    } finally {
      f.stopping.abort()
      await delivery.stop()
      await Promise.allSettled(pending === undefined ? [] : [pending])
      await f.close()
    }
  },
)

test("a Retry's no-gift loss check remains cancellable while the delivery recovers its hook", async () => {
  const f = fixture()
  const item = person("first")
  const end = new AbortController()
  const looked = Promise.withResolvers<void>()
  const records: CodexHostRecords = {
    ...f.records,
    async openInputs(...args) {
      const open = await f.records.openInputs(...args)
      looked.resolve()
      return open
    },
  }
  const takes = f.takes(records)
  let lost: Promise<boolean> | undefined
  try {
    await accept(f.records, [item])
    f.rollout.append(turnStarted)
    await putInbox(f.inbox, item)
    expect(await takeInbox(f.inbox, "hook")).toHaveLength(1)
    lost = takes.isLost(THREAD, item.identity, end.signal)
    await looked.promise
    f.rollout.append(turnEnded)
    end.abort(new Error("the owning delivery was cancelled before its row"))
    await expect(lost).rejects.toThrow()
  } finally {
    end.abort()
    await Promise.allSettled(lost === undefined ? [] : [lost])
    await f.close()
  }
})

test("a notice of the plugin itself, which no record names, is settled once the hook takes it", async () => {
  const f = fixture()
  const takes = f.takes()
  const delivery = deliveryOf(f, takes)
  let done = false
  let pending: Promise<unknown> | undefined
  try {
    f.rollout.append(turnStarted)
    delivery.turnStarted()
    pending = codexCardNotifier(delivery.deliver)
      .notification({ content: "envoy:\n  notice: messages were missed" })
      .then(() => {
        done = true
      })
    pending.catch(() => undefined)
    await until(
      "the notice waiting for its hook",
      () =>
        existsSync(join(f.inbox, "waiting")) && readdirSync(join(f.inbox, "waiting")).length === 1,
    )
    await delivery.sessionResumed()
    expect(done).toBe(false)
    expect(await takeInbox(f.inbox, "hook")).toHaveLength(1)
    await until("the notice to settle while the turn still runs", () => done)
    await delivery.turnEnded()
    expect(queuedCalls(f.calls)).toEqual([])
  } finally {
    f.stopping.abort()
    await delivery.stop()
    await Promise.allSettled(pending === undefined ? [] : [pending])
    await f.close()
  }
})

test("dropped hook output with a concurrent Retry is queued once through its original delivery", async () => {
  const run = openConversation(THREAD)
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted, toolCallRow())
  await run.start(journal)
  const message = "019c0000-0000-7000-8000-000000000001"
  const first = run.send(run.person(message, "Ship it."))
  expect(await run.postToolUse()).toContain("Ship it.")
  const retry = run.send(run.person(message, "Ship it.", { attempt: 2 }))
  journal.append(turnEnded)
  const queued = await run.nextRun()
  expect(queued.message).toBe(`Ship it.\n${MAY_BE_A_REPEAT}`)
  queued.end()
  queued.take()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until(
    "both attempts to be confirmed by the one row",
    () => first.answers().includes("done") && retry.answers().includes("done"),
  )
  expect(run.queuedRuns()).toBe(1)
  expect(run.recorded()).toMatchObject([
    { attempt: 1, kind: "conversation", row: 1 },
    { attempt: 2, kind: "passed-over" },
  ])
})

test.each(["{", "{}"])(
  "a damaged sent file that holds %s does not hide another run and is logged once, in one line",
  async (text) => {
    const directory = join(scratch(), "inbox")
    recordQueued(
      directory,
      "valid words",
      { content: "valid words", dispatchMessageId: "valid" },
      1_000,
    )
    const file = join(directory, "sent", `${"f".repeat(64)}.json`)
    writeFileSync(file, text)
    const warnings: string[] = []
    const warning = spyOn(process.stderr, "write").mockImplementation((text) => {
      warnings.push(String(text))
      return true
    })
    try {
      for (let read = 0; read < 2; read += 1) {
        expect(
          (await sentRuns(directory)).map((run) =>
            "messageId" in run ? run.messageId : undefined,
          ),
        ).toEqual(["valid"])
      }
      expect(warnings).toHaveLength(1)
      expect(warnings[0]).toContain(file)
      expect(warnings[0]?.trimEnd()).not.toContain("\n")
    } finally {
      warning.mockRestore()
    }
  },
)

test("a queue history is no shorter one while its directory or one file of it cannot be read", async () => {
  const directory = join(scratch(), "inbox")
  for (const id of ["first", "second"]) {
    recordQueued(directory, id, { content: id, dispatchMessageId: id }, 1_000)
  }
  const sent = join(directory, "sent")
  const [file = ""] = readdirSync(sent)
  const disk = blockedPaths()
  disk.block(join(sent, file))
  await expect(sentRuns(directory)).rejects.toThrow()
  disk.release()
  expect(await sentRuns(directory)).toHaveLength(2)

  rmSync(sent, { recursive: true })
  writeFileSync(sent, "not a directory")
  await expect(sentRuns(directory)).rejects.toThrow()
})

test("a waiting message is none where its file is gone or damaged, and not known where it cannot be read", async () => {
  const directory = join(scratch(), "inbox")
  const item = person("first")
  const name = await putInbox(directory, item)
  const disk = blockedPaths()
  disk.block(join(directory, "waiting", name))
  await expect(readWaiting(directory, name)).rejects.toThrow(join(directory, "waiting", name))
  disk.release()
  expect(await readWaiting(directory, name)).toEqual(item)
  writeFileSync(join(directory, "waiting", name), "{")
  expect(await readWaiting(directory, name)).toBeUndefined()
  expect(await readWaiting(directory, "gone.json")).toBeUndefined()
})

test.each(["hook", "server"] as const)(
  "a waiting file that the %s cannot read, or that is damaged, keeps its place, is told once and holds no other",
  async (taker) => {
    const directory = join(scratch(), "inbox")
    const waiting = join(directory, "waiting")
    const names = [
      await putInbox(directory, person("unread")),
      await putInbox(directory, person("damaged")),
      await putInbox(directory, person("good")),
    ]
    const [unread = "", damaged = "", good = ""] = names
    writeFileSync(join(waiting, damaged), "{")
    const disk = blockedPaths()
    disk.block(join(waiting, unread))
    const taken = async () => (await takeInbox(directory, taker)).map(({ name }) => name)
    const left = async () => (await readdir(waiting)).filter((name) => name.endsWith(".json"))
    const warning = spyOn(process.stderr, "write").mockImplementation(() => true)
    try {
      expect([await taken(), await taken()]).toEqual([[good], []])
      expect((await left()).sort()).toEqual([unread, damaged])
      const told = warning.mock.calls.map(([line]) => String(line))
      expect(
        [unread, damaged].map((name) => told.filter((line) => line.includes(name)).length),
      ).toEqual([1, 1])
      expect(told).toHaveLength(2)
    } finally {
      warning.mockRestore()
    }
    disk.release()
    expect(await taken()).toEqual([unread])
    expect(await left()).toEqual([damaged])
  },
)

test("mail in a directory that cannot be listed is told once, and is taken once it can be", async () => {
  const directory = join(scratch(), "inbox")
  const waiting = join(directory, "waiting")
  const name = await putInbox(directory, person("first"))
  renameSync(waiting, `${waiting}.away`)
  writeFileSync(waiting, "not a directory")
  const warning = spyOn(process.stderr, "write").mockImplementation(() => true)
  try {
    expect([await takeInbox(directory, "server"), await takeInbox(directory, "server")]).toEqual([
      [],
      [],
    ])
    expect(warning.mock.calls.map(([line]) => String(line))).toEqual([
      expect.stringContaining(waiting),
    ])
  } finally {
    warning.mockRestore()
  }
  rmSync(waiting)
  renameSync(`${waiting}.away`, waiting)
  expect((await takeInbox(directory, "server")).map((taken) => taken.name)).toEqual([name])
})

test("a message whose file cannot be read once it was taken still reaches its taker", async () => {
  const directory = join(scratch(), "inbox")
  const item = person("first")
  const name = await putInbox(directory, item)
  const disk = blockedPaths()
  const taken = await takeInbox(directory, "server", undefined, async () => {
    disk.block(join(directory, "waiting", name))
  })
  expect(taken).toEqual([{ name, item }])
})

test("a run is not recorded over earlier runs of its words that cannot be read, and is over a torn record of them", async () => {
  const directory = join(scratch(), "inbox")
  const recordFor = (dispatchMessageId: string) =>
    recordQueued(directory, "words", { content: "words", dispatchMessageId }, 1_000)
  const messages = async () =>
    (await sentRuns(directory)).map((run) => ("messageId" in run ? run.messageId : undefined))
  recordFor("first")
  const [name = ""] = readdirSync(join(directory, "sent"))
  const file = join(directory, "sent", name)
  const kept = join(directory, name)
  renameSync(file, kept)
  symlinkSync(file, file)
  expect(() => recordFor("unread")).toThrow()
  rmSync(file)
  renameSync(kept, file)
  recordFor("second")
  expect(await messages()).toEqual(["first", "second"])

  writeFileSync(file, "{")
  recordFor("third")
  expect(await messages()).toEqual(["third"])
})

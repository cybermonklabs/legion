import { Database } from "bun:sqlite"
import { expect, spyOn, test } from "bun:test"
import {
  chmod,
  type FileHandle,
  open,
  readFile,
  rename,
  symlink,
  writeFile,
} from "node:fs/promises"
import { join, resolve } from "node:path"
import { LegionWaitNewsRequest } from "@legion/contracts/legion-api"
import { OWED_READ_BOUND_MS } from "@legion/pi-shared/phase-reminder"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { until } from "@legion/test-fixtures/wait"
import { createCodexDelivery } from "../src/codex/codex-delivery"
import {
  codexInboxDirectory,
  hookTakeState,
  noteHookTake,
  putInbox,
  takeInbox,
} from "../src/codex/codex-inbox"
import { processIdentity } from "../src/codex/codex-process-reads"
import {
  attemptManagedCodexAdmission,
  codexHookContextDigest,
  codexPhaseNewsDirectory,
  completeCodexHookOutput,
  confirmCodexWait,
  hasPendingCodexHookTake,
  type PhaseSource,
  prepareCodexHookNews,
  prepareCodexWait,
  prepareManagedCodexHandoff,
  readCodexPhaseNews,
  readCodexWait,
  readManagedCodexHandoff,
  readManagedCodexHandoffsOf,
  refuseCodexWait,
  retainManagedCodexAcceptance,
  returnCodexHookTake,
} from "../src/legion/codex-phase-news"
import {
  databaseIn,
  endsBeforeMoreTries,
  lockFromAnotherProgram,
  markThread,
  type Routes,
  recordRefusals,
  sourceIn,
  startLifecycle,
} from "./codex-lifecycle-fixture"
import { codexRoleFixture, registration, threadId } from "./codex-role-fixture"
import { codexHomes, recordFor, startCodexServer } from "./codex-server-process"
import { recordedTakes } from "./recorded-takes"
import { collected } from "./row-deadline"
import { takenIsShown } from "./taken-is-shown"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const { scratch } = codexRoleFixture()

test("a Codex worker's lifecycle goes on after another program held the phase database for longer than one wait", async () => {
  const home = scratch()
  const refused = await recordRefusals(home)
  await using role = await startLifecycle(home, {}, { lifecyclePreload: refused.preload })
  await role.handled()
  await using lock = await lockFromAnotherProgram(home)
  await role.send({ event: "probe" }, { event: "turn-started", text: "Implement the change." })
  await until(
    "the lifecycle to meet the lock again",
    async () => (await refused.count()) >= 2 || role.stderr(),
  )
  expect(role.stderr()).toBe("")
  await lock.release()
  await role.handled()
  expect(await role.close()).toBe("")
})

test("the lifecycle ends with its input although the phase database stays locked", async () => {
  const home = scratch()
  const refused = await recordRefusals(home)
  await using role = await startLifecycle(
    home,
    { owed: () => Response.json({ owes: false }) },
    {
      lifecyclePreload: refused.preload,
      env: { LEGION_STALL_RESUME_MS: "25", LEGION_STALL_REMINDER_MS: "25" },
    },
  )
  await role.handled()
  await using _lock = await lockFromAnotherProgram(home)
  await until("the reminder to meet the lock", refused.count)
  const end = role.finish()
  expect(await endsBeforeMoreTries(end, refused)).toBe(true)
  expect(await end).toMatchObject({ code: 0 })
})

test("the lifecycle ends with its input inside an event that waits for the lock", async () => {
  const home = scratch()
  const refused = await recordRefusals(home)
  await using role = await startLifecycle(home, {}, { lifecyclePreload: refused.preload })
  await role.handled()
  await using _lock = await lockFromAnotherProgram(home)
  await role.send({ event: "probe" })
  await until("the event to meet the lock", refused.count)
  const end = role.finish()
  expect(await endsBeforeMoreTries(end, refused)).toBe(true)
  expect(await end).toEqual({
    code: 1,
    stderr: "legion: The Codex phase reminder stopped: database is locked\n",
  })
})

const DAEMON_BOUND_MS = 1_000
const shorterDaemonBound = `
const later = globalThis.setTimeout
globalThis.setTimeout = (run, ms, ...args) =>
  later(run, ms === ${OWED_READ_BOUND_MS} ? ${DAEMON_BOUND_MS} : ms, ...args)
`

test("the lifecycle handles an input although the daemon does not say what is owed", async () => {
  const home = scratch()
  const lifecyclePreload = join(home, "shorter-daemon-bound.ts")
  await writeFile(lifecyclePreload, shorterDaemonBound)
  await prepareCodexWait(sourceIn(home), {
    waitingOn: "CI",
    wakeAt: new Date(Date.now() + 60_000).toISOString(),
  })
  const answer = Promise.withResolvers<Response>()
  await using role = await startLifecycle(
    home,
    { owed: () => answer.promise },
    { lifecyclePreload },
  )
  try {
    await role.send({ event: "turn-started", text: "The check is done." })
    await role.handled()
    expect(await role.close()).toContain("wait declaration could not be reconciled")
  } finally {
    answer.resolve(new Response(null, { status: 503 }))
  }
})

async function lockEveryStep(home: string) {
  const record = join(home, "locked-opens")
  const longLock = join(home, "long-lock")
  const preload = join(home, "lock-every-step.ts")
  await writeFile(
    preload,
    `
import { Database } from "bun:sqlite"
import { appendFileSync, existsSync } from "node:fs"
${shorterDaemonBound}
const { exec, transaction } = Database.prototype
const whileLocked = (path, step) => {
  const holder = new Database(path)
  exec.call(holder, "PRAGMA busy_timeout = 5000; BEGIN EXCLUSIVE")
  try {
    return step()
  } finally {
    holder.close()
  }
}
let locked = false
Database.prototype.exec = function (sql, ...args) {
  if (!sql.includes("CREATE TABLE")) return exec.call(this, sql, ...args)
  const quick = sql.replace(/busy_timeout = \\d+/, "busy_timeout = 1")
  const open = () => exec.call(this, quick, ...args)
  locked = !locked
  if (!locked) return open()
  appendFileSync(${JSON.stringify(record)}, "locked\\n")
  return whileLocked(this.filename, open)
}
let lockedSince
Database.prototype.transaction = function (body) {
  const run = transaction.call(this, body)
  if (!existsSync(${JSON.stringify(longLock)})) return run
  lockedSince ??= performance.now()
  return performance.now() - lockedSince > ${DAEMON_BOUND_MS + 100} ? run : () => whileLocked(this.filename, run)
}
`,
  )
  return {
    preload,
    lockTheOwedReadPastTheDaemonsBound: () => writeFile(longLock, ""),
    opens: async () => (await readFile(record, "utf8")).trim().split("\n").length,
  }
}

test("each step of the lifecycle that meets a locked phase database is done after the lock, and once", async () => {
  const home = scratch()
  const inbox = codexInboxDirectory(home, threadId)
  const source = sourceIn(home)
  const standing: { wait?: { id: string; waitingOn: string; wakeAt: string } } = {}
  const reported: string[] = []
  let owedReads = 0
  const routes: Routes = {
    owed: () => {
      owedReads += 1
      return Response.json({ owes: true, work: "the implementation", wait: standing.wait })
    },
    "wait-news": (body) => {
      const { waitId } = LegionWaitNewsRequest.parse(body)
      reported.push(waitId)
      const ended = standing.wait?.id === waitId
      if (ended) delete standing.wait
      return Response.json({ ended })
    },
  }
  const declare = async (id: string) => {
    const wait = {
      waitingOn: `the check of ${id}`,
      wakeAt: new Date(Date.now() + 60_000).toISOString(),
    }
    const sequence = await prepareCodexWait(source, wait)
    standing.wait = { id, ...wait }
    return { sequence, wakeAt: wait.wakeAt }
  }
  const turnId = crypto.randomUUID()

  const earlier = sourceIn(home, registration.generation - 1)
  const taken = await reserveForHook(earlier, inbox, turnId)
  await takeByHook(inbox, taken.entry)
  const untaken = await reserveForHook(earlier, inbox, turnId)

  const first = await declare("first-wait")
  const consumed = await prepareManagedCodexHandoff(source, inbox, "consumed.json", {
    dispatchMessageId: crypto.randomUUID(),
    content: "A message the native queue took",
  })
  await attemptManagedCodexAdmission(
    source,
    consumed.clientId,
    () => undefined,
    () => undefined,
  )
  const receipt = join(codexPhaseNewsDirectory(home, threadId), consumed.clientId)
  await writeFile(`${receipt}.json`, JSON.stringify({ threadId }), { mode: 0o600 })
  await writeFile(
    `${receipt}.consumed.json`,
    JSON.stringify({
      threadId,
      clientId: consumed.clientId,
      declarationSequence: first.sequence,
    }),
    { mode: 0o600 },
  )

  const locked = await lockEveryStep(home)
  await using role = await startLifecycle(home, routes, { lifecyclePreload: locked.preload })
  await role.handled()
  let readsBefore = Number.POSITIVE_INFINITY
  await until("the resumed reminder to report the first wait and read what is owed", () => {
    if (reported.length > 0) readsBefore = Math.min(readsBefore, owedReads)
    return owedReads > readsBefore || role.stderr()
  })
  expect(role.stderr()).toBe("")

  const second = await declare("second-wait")
  await confirmCodexWait(source, second.sequence, "second-wait", second.wakeAt)
  const refused = await prepareCodexWait(source, {
    waitingOn: "a check the daemon refuses",
    wakeAt: second.wakeAt,
  })
  const shown = await reserveForHook(source, inbox, turnId)
  await takeByHook(inbox, shown.entry)
  await refuseCodexWait(source, refused)
  const digest = codexHookContextDigest("What the hook showed")
  await completeCodexHookOutput(source, inbox, [shown.entry], digest, shown.reservation)
  await role.send({ event: "turn-started" }, { event: "hook-context", turnId, digest })
  await role.handled()
  expect(reported).toEqual(["first-wait", "second-wait"])

  await role.send({ event: "turn-ended", turnId, lastAssistantText: "Waiting." })
  await role.handled()
  const third = await declare("third-wait")
  await locked.lockTheOwedReadPastTheDaemonsBound()
  await role.send({ event: "turn-started", text: "The check is done." })
  await role.handled()
  expect(reported).toEqual(["first-wait", "second-wait", "third-wait"])
  expect(await role.close()).toBe("")

  for (const { sequence } of [first, second, third]) {
    expect(await readCodexWait(source, sequence)).toMatchObject({ retired: 1 })
  }
  expect(await recordedTakes(home, threadId)).toEqual(
    new Set([consumed.messageId, shown.messageId]),
  )
  expect((await readManagedCodexHandoff(source, inbox, "consumed.json"))?.admission).toBe(
    "accepted",
  )
  expect((await readCodexPhaseNews(source, true)).hooks).toEqual([
    expect.objectContaining({ entry: taken.entry, reservation: taken.reservation }),
    expect.objectContaining({ entry: untaken.entry, reservation: null }),
  ])
  expect(await hookTakeState(inbox, taken.entry)).toBe("hook")
  expect(await hookTakeState(inbox, untaken.entry)).toBe("waiting")
  expect(await locked.opens()).toBeGreaterThan(20)
})

async function reserveForHook(source: PhaseSource, inbox: string, turnId: string) {
  const messageId = crypto.randomUUID()
  const entry = await putInbox(inbox, {
    content: "A person's message",
    dispatchMessageId: messageId,
    take: { sessionId: threadId, messageId },
  })
  const reservation = crypto.randomUUID()
  const take = { messageId, turnId, reservation }
  expect(await prepareCodexHookNews(source, inbox, entry, take)).toBe(true)
  return { entry, messageId, reservation }
}

async function takeByHook(inbox: string, entry: string): Promise<void> {
  const taken = await takeInbox(inbox, "hook", undefined, async (name) =>
    name === entry ? undefined : false,
  )
  expect(taken.map(({ name }) => name)).toEqual([entry])
}

type Holder = "a writer" | "a reader" | undefined

function meetLocks(...holders: readonly Holder[]) {
  const { close, exec } = Database.prototype
  const held = new Map<Database, Database>()
  let opens = 0
  const opening = spyOn(Database.prototype, "exec").mockImplementation(function (
    this: Database,
    sql,
    ...args
  ) {
    if (!sql.includes("CREATE TABLE")) return exec.call(this, sql, ...args)
    const opened = exec.call(this, sql.replace(/busy_timeout = \d+/, "busy_timeout = 1"), ...args)
    const holder = holders[opens]
    opens += 1
    if (holder === undefined) return opened
    const other = new Database(this.filename)
    held.set(this, other)
    exec.call(other, holder === "a writer" ? "BEGIN IMMEDIATE" : "BEGIN")
    other.query("SELECT count(*) FROM phase_input").get()
    return opened
  })
  const closing = spyOn(Database.prototype, "close").mockImplementation(function (
    this: Database,
    ...args
  ) {
    close.apply(this, args)
    const other = held.get(this)
    if (other !== undefined) close.call(other)
    held.delete(this)
  })
  return {
    opens: () => opens,
    [Symbol.dispose]() {
      opening.mockRestore()
      closing.mockRestore()
    },
  }
}

test("a wait declared while the phase database is locked is recorded and published once", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const wait = { waitingOn: "CI", wakeAt: new Date(Date.now() + 60_000).toISOString() }
  let sequence: number
  {
    using locks = meetLocks("a writer", undefined, "a reader", undefined, "a writer", undefined)
    sequence = await prepareCodexWait(source, wait)
    expect(locks.opens()).toBe(6)
  }
  expect((await readCodexPhaseNews(source, false)).wait).toMatchObject({ sequence, id: null })
  using database = new Database(databaseIn(home), { readonly: true })
  expect(database.query("SELECT sequence FROM phase_input").all()).toEqual([{ sequence }])
  expect(database.query("SELECT sequence FROM wait_publication").all()).toEqual([{ sequence }])
})

test("a hook's take goes back once when its transaction meets a lock at its start and at its commit", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const inbox = codexInboxDirectory(home, threadId)
  const { entry, reservation } = await reserveForHook(source, inbox, crypto.randomUUID())
  await takeByHook(inbox, entry)
  {
    using locks = meetLocks("a writer", "a reader", undefined)
    await returnCodexHookTake(source, inbox, entry, reservation)
    expect(locks.opens()).toBe(3)
  }
  expect(await hookTakeState(inbox, entry)).toBe("waiting")
  expect((await readCodexPhaseNews(source, true)).hooks).toEqual([
    expect.objectContaining({ entry, reservation: null }),
  ])
})

test("a second return of a hook's take leaves the take of a later hook alone", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const inbox = codexInboxDirectory(home, threadId)
  const { entry, messageId, reservation } = await reserveForHook(source, inbox, crypto.randomUUID())
  await takeByHook(inbox, entry)
  await returnCodexHookTake(source, inbox, entry, reservation)
  await returnCodexHookTake(source, inbox, entry, reservation)
  expect(await hookTakeState(inbox, entry)).toBe("waiting")

  const later = { messageId, turnId: crypto.randomUUID(), reservation: crypto.randomUUID() }
  expect(await prepareCodexHookNews(source, inbox, entry, later)).toBe(true)
  await takeByHook(inbox, entry)
  await returnCodexHookTake(source, inbox, entry, reservation)
  expect(await hookTakeState(inbox, entry)).toBe("hook")
  expect((await readCodexPhaseNews(source, true)).hooks).toEqual([
    expect.objectContaining({ entry, reservation: later.reservation }),
  ])
})

test("the end of a turn leaves each take of a hook to the delivery, with a note or without one", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const inbox = codexInboxDirectory(home, threadId)
  const turnId = crypto.randomUUID()
  const older = await reserveForHook(source, inbox, turnId)
  await takeByHook(inbox, older.entry)
  const noted = await reserveForHook(source, inbox, turnId)
  const running = processIdentity(process.pid)
  await noteHookTake(inbox, noted.entry, {
    id: noted.reservation,
    hook: running,
    codex: running,
    turnId,
    toolUseId: "call_1",
  })
  await takeByHook(inbox, noted.entry)
  await using role = await startLifecycle(home, {
    owed: () => Response.json({ owes: false, work: "" }),
  })
  await role.handled()
  await role.send(
    { event: "turn-started" },
    { event: "turn-ended", turnId, lastAssistantText: "Done." },
  )
  await role.handled()
  expect(await hookTakeState(inbox, older.entry)).toBe("hook")
  expect(await hookTakeState(inbox, noted.entry)).toBe("hook")
  expect(await role.close()).toBe("")
})

test("an acceptance that meets a reader keeps the one request that holds the proof", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const proofs = ["the only proof"]
  const create = () => ({ key: crypto.randomUUID(), proof: proofs.pop() })
  const messageId = crypto.randomUUID()
  await readCodexPhaseNews(source, false)
  {
    using locks = meetLocks("a reader", undefined)
    expect(await retainManagedCodexAcceptance(source, messageId, 1, create)).toMatchObject({
      proof: "the only proof",
    })
    expect(locks.opens()).toBe(2)
  }
  expect(await retainManagedCodexAcceptance(source, messageId, 1)).toMatchObject({
    proof: "the only proof",
  })
})

test("a card finds the kept handoff of its message once the phase database is free again", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const messageId = crypto.randomUUID()
  const kept = await prepareManagedCodexHandoff(
    source,
    codexInboxDirectory(home, threadId),
    "kept.json",
    { dispatchMessageId: messageId, eventId: "evt-kept", content: "A person's message" },
  )
  await using lock = await lockFromAnotherProgram(home)
  using statements = spyOn(Database.prototype, "exec")
  const found = readManagedCodexHandoffsOf(source, { messageId, eventId: "evt-kept" }).catch(
    (error: Error) => error.message,
  )
  await until("the read to meet the lock", () =>
    statements.mock.results.some(({ type }) => type === "throw"),
  )
  await lock.release()
  expect(await found).toEqual([kept])
})

test("a phase database of an earlier build that meets a writer still gets the attempt's column", async () => {
  const home = scratch()
  const source = sourceIn(home)
  await readCodexPhaseNews(source, false)
  using database = new Database(databaseIn(home))
  database.run("ALTER TABLE managed_handoff DROP COLUMN attempt")
  {
    using locks = meetLocks("a writer", undefined)
    await readCodexPhaseNews(source, false)
    expect(locks.opens()).toBe(2)
  }
  expect(
    database.query("SELECT name FROM pragma_table_info('managed_handoff')").all(),
  ).toContainEqual({ name: "attempt" })
})

test("a queue attempt that meets a reader checks the queue again and places its receipt once", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const inbox = codexInboxDirectory(home, threadId)
  const { clientId, entry } = await prepareManagedCodexHandoff(source, inbox, "queued.json", {
    dispatchMessageId: crypto.randomUUID(),
    content: "A person's message",
  })
  let checks = 0
  let receipts = 0
  {
    using _locks = meetLocks("a reader", undefined)
    await attemptManagedCodexAdmission(
      source,
      clientId,
      () => {
        checks += 1
      },
      () => {
        receipts += 1
      },
    )
  }
  expect({ checks, receipts }).toEqual({ checks: 2, receipts: 1 })
  expect((await readManagedCodexHandoff(source, inbox, entry))?.admission).toBe("attempted")
})

test("a queue attempt checks the queue again after it waited for another program's lock", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const inbox = codexInboxDirectory(home, threadId)
  const { clientId } = await prepareManagedCodexHandoff(source, inbox, "queued.json", {
    dispatchMessageId: crypto.randomUUID(),
    content: "A person's message",
  })
  await using lock = await lockFromAnotherProgram(home, {
    begin: "BEGIN IMMEDIATE",
    heldAfterReleaseMs: 300,
  })
  let checks = 0
  let released: Promise<void> | undefined
  await attemptManagedCodexAdmission(
    source,
    clientId,
    () => {
      checks += 1
      released ??= lock.release()
    },
    () => undefined,
  )
  await released
  expect(checks).toBeGreaterThan(1)
})

function writeFromAnotherProgram(home: string): string {
  return Bun.spawnSync(
    [
      process.execPath,
      "-e",
      `
const { Database } = require("bun:sqlite")
const database = new Database(${JSON.stringify(databaseIn(home))})
database.exec("PRAGMA busy_timeout = 50")
try {
  database.run("INSERT INTO retired_wait (claim_token, wait_id) VALUES ('another program', 'a wait')")
  process.stdout.write("wrote")
} catch (error) {
  process.stdout.write(error.message)
}
`,
    ],
    { stderr: "inherit" },
  ).stdout.toString()
}

async function holdNextFileClose(path: string) {
  const file = await open(path, "w")
  const prototype: FileHandle = Object.getPrototypeOf(file)
  await file.close()
  const { close } = prototype
  let land: (() => void) | undefined
  const closing = spyOn(prototype, "close").mockImplementation(function (this: FileHandle) {
    if (land !== undefined) return close.call(this)
    const closed = Promise.withResolvers<void>()
    land = () => closed.resolve(close.call(this))
    return closed.promise
  })
  return {
    held: () => land !== undefined,
    land: () => land?.(),
    [Symbol.dispose]: () => closing.mockRestore(),
  }
}

test("a queue attempt keeps its lock when a file close that another step began lands inside it", async () => {
  const home = scratch()
  const source = sourceIn(home)
  const inbox = codexInboxDirectory(home, threadId)
  const { clientId, entry } = await prepareManagedCodexHandoff(source, inbox, "queued.json", {
    dispatchMessageId: crypto.randomUUID(),
    content: "A person's message",
  })
  using files = await holdNextFileClose(join(home, "a-file"))
  let readEnded = false
  const read = readCodexPhaseNews(source, false).finally(() => {
    readEnded = true
  })
  await until("the read to end or to begin a file close", () => readEnded || files.held())
  let anotherProgram: string | undefined
  await attemptManagedCodexAdmission(
    source,
    clientId,
    () => undefined,
    () => {
      files.land()
      anotherProgram = writeFromAnotherProgram(home)
    },
  )
  await read
  expect(anotherProgram).toBe("database is locked")
  expect((await readManagedCodexHandoff(source, inbox, entry))?.admission).toBe("attempted")
})

test("a stop at a lock asks the phase database for a waiting message once more, whatever waits behind the lock", async () => {
  const home = scratch()
  const stopping = new AbortController()
  const source = { ...sourceIn(home), retryLockedUntil: stopping.signal }
  const inbox = codexInboxDirectory(home, threadId)
  const messageId = crypto.randomUUID()
  let checks = 0
  const delivery = createCodexDelivery({
    answer: takenIsShown,
    sessionId: () => threadId,
    inboxDirectory: () => inbox,
    async prepareManagedHandoff(proposed, item) {
      const { entry } = await prepareManagedCodexHandoff(source, inbox, proposed.entry, item)
      return { inbox, entry, item, stage: true }
    },
    async managedHandoffTaken({ entry }) {
      checks += 1
      return (await readManagedCodexHandoff(source, inbox, entry))?.hostConfirmed === 1
    },
    keepManagedHandoff: ({ entry }) => hasPendingCodexHookTake(source, inbox, entry),
    queue: async () => undefined,
    warn: () => undefined,
  })
  delivery.turnStarted()
  const outcome = delivery
    .deliver({
      content: "A person's message",
      dispatchMessageId: messageId,
      take: { sessionId: threadId, messageId },
    })
    .then(
      () => "taken",
      (error: Error) => error.message,
    )
  await until("the message to wait for its take", () => checks > 0)
  await using _lock = await lockFromAnotherProgram(home)
  using statements = spyOn(Database.prototype, "exec")
  await until("a sweep to meet the lock", () =>
    statements.mock.results.some(({ type }) => type === "throw"),
  )
  void delivery.turnEnded()
  void delivery.turnEnded()
  const beforeTheStop = checks
  stopping.abort()
  await delivery.stop()
  expect(await outcome).toBe(
    "the Codex session's delivery stopped before the hook's take was confirmed",
  )
  expect(checks - beforeTheStop).toBe(1)
})

test("the phase database is refused unless it is a private file of the worker", async () => {
  const home = scratch()
  const source = sourceIn(home)
  await readCodexPhaseNews(source, false)
  const refusal = "The Codex phase inputs must be a private file owned by the worker"
  await chmod(databaseIn(home), 0o644)
  await expect(readCodexPhaseNews(source, false)).rejects.toThrow(refusal)
  await chmod(databaseIn(home), 0o600)
  const elsewhere = join(home, "elsewhere.sqlite")
  await rename(databaseIn(home), elsewhere)
  await symlink(elsewhere, databaseIn(home))
  await expect(readCodexPhaseNews(source, false)).rejects.toThrow(refusal)
})

test("a hook that meets a locked phase database leaves the message waiting and ends", async () => {
  const home = scratch()
  const inbox = codexInboxDirectory(home, threadId)
  const refused = await recordRefusals(home)
  const messageId = crypto.randomUUID()
  const entry = await putInbox(inbox, {
    content: "A person's message",
    dispatchMessageId: messageId,
    take: { sessionId: threadId, messageId },
  })
  await readCodexPhaseNews(sourceIn(home), false)
  await using _lock = await lockFromAnotherProgram(home)
  const hook = Bun.spawn(
    [
      process.execPath,
      "--preload",
      refused.preload,
      resolve(import.meta.dir, "../hooks/codex-tool-hook.ts"),
    ],
    {
      env: {
        ...NO_TRANSPILER_CACHE,
        HOME: home,
        CODEX_HOME: home,
        PLUGIN_DATA: home,
        LEGION_CODEX_THREAD_FILE: await markThread(home),
        LEGION_GENERATION: String(registration.generation),
      },
      stdin: new TextEncoder().encode(
        JSON.stringify({
          session_id: threadId,
          turn_id: crypto.randomUUID(),
          transcript_path: join(home, "sessions", `rollout-2026-01-01T00-00-00-${threadId}.jsonl`),
        }),
      ),
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  const said = collected(hook.stdout)
  const errors = collected(hook.stderr)
  try {
    expect(await endsBeforeMoreTries(hook.exited, refused)).toBe(true)
    await Promise.all([said.ended, errors.ended])
    expect({ code: hook.exitCode, said: said.text() }).toEqual({ code: 0, said: "" })
    expect(errors.text()).toContain("the message is still waiting")
    expect(await hookTakeState(inbox, entry)).toBe("waiting")
  } finally {
    hook.kill()
    await hook.exited
  }
})

test("the plugin's server stops although the phase database stays locked", async () => {
  const root = scratch()
  const homes = codexHomes(root, {
    enabled: true,
    url: "http://127.0.0.1:9",
    natsUrls: ["nats://127.0.0.1:9"],
  })
  const refused = await recordRefusals(root)
  const machineToken = join(root, "machine-token")
  await writeFile(machineToken, `${fixtureSecret("pod")}\n`, { mode: 0o600 })
  await recordFor(homes.pluginData, threadId, homes)
  await putInbox(codexInboxDirectory(homes.pluginData, threadId), {
    content: "A message left from an earlier server",
  })
  await readCodexPhaseNews(sourceIn(homes.codexHome), false)
  await using _lock = await lockFromAnotherProgram(homes.codexHome)
  const server = startCodexServer(
    {
      HOME: homes.home,
      PLUGIN_DATA: homes.pluginData,
      CODEX_HOME: homes.codexHome,
      LEGION_CODEX_THREAD_FILE: await markThread(homes.codexHome),
      LEGION_GENERATION: String(registration.generation),
      DISPATCH_TOKEN_BROKER: "1",
      AGENT_SECRETS_URL: "http://127.0.0.1:9",
      AGENT_SECRETS_KEY_DIR: root,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: machineToken,
      BUN_OPTIONS: `--preload=${refused.preload}`,
    },
    root,
  )
  try {
    await until(
      "the plugin's server to meet the lock",
      async () => (await refused.count()) > 0 || server.process.exitCode !== null,
    )
    expect(server.process.exitCode).toBeNull()
    await server.process.stdin.end()
    expect(await endsBeforeMoreTries(server.process.exited, refused)).toBe(true)
  } finally {
    await server.stop()
  }
})

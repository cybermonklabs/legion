import { dlopen, FFIType, read as ffiRead } from "bun:ffi"
import { expect, test } from "bun:test"
import { AsyncLocalStorage } from "node:async_hooks"
import {
  constants,
  existsSync,
  fstatSync,
  readFileSync,
  type Stats,
  statSync,
  writeSync,
} from "node:fs"
import {
  appendFile,
  type FileHandle,
  open,
  readFile,
  rename,
  rm,
  stat,
  symlink,
  unlink,
  writeFile,
} from "node:fs/promises"
import { constants as osConstants } from "node:os"
import { dirname, join } from "node:path"
import type {
  HostRecord,
  RecordPrefixReference,
  RecordView,
} from "@legion/envoy-client/host/records"
import { settledInRealTime, turn } from "@legion/test-fixtures/fake-clock"
import { memoryRoot } from "@legion/test-fixtures/memory-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  createHostFileRecords,
  type HostFileSteps,
  hostFileSteps,
  withHostFileLock,
} from "./host-file-records"

const temp = temporaryDirectories("host-file-records-", { root: memoryRoot() })
const binding = { sessionId: "session-a", journalId: "journal-a" }
const journal = { journalId: "journal-a", incarnation: "native-a" }
const record = (id: string): HostRecord => ({
  format: 1,
  required: true,
  ...binding,
  id,
  recordedAt: 1,
  kind: "relay-position",
  payload: { consumer: id, sequence: 1 },
})
function store(file: string, steps?: HostFileSteps, of = binding) {
  return createHostFileRecords({
    file,
    binding: of,
    journal: async () => ({ kind: "found", value: { ...journal, journalId: of.journalId } }),
    findRow: async () => ({ kind: "absent" }),
    confirmRows: async () => ({ kind: "absent" }),
    steps,
  })
}

async function restoredFile(id: string) {
  const file = join(temp(), "records.jsonl")
  const staged = `${file}.restore`
  expect((await store(staged).append(binding, [record(id)])).kind).toBe("committed")
  await rename(staged, file)
  return file
}

test("new absence differs from initialized missing corrupt and unreadable records", async () => {
  const file = join(temp(), "records.jsonl")
  expect(await store(file).read(binding)).toEqual({ kind: "absent" })
  expect((await store(file).append(binding, [record("one")])).kind).toBe("committed")
  await unlink(file)
  expect((await store(file).read(binding)).kind).toBe("unavailable")
  expect((await store(file).append(binding, [record("two")])).kind).toBe("unavailable")
  await writeFile(file, "not JSON\n")
  expect((await store(file).read(binding)).kind).toBe("unavailable")
  expect((await store(join(file, "not-a-file")).read(binding)).kind).toBe("unavailable")
})

test("of two processes that each save a record only where nobody has, one saves it", async () => {
  const file = join(temp(), "records.jsonl")
  const processes = [store(file), store(file)]
  for (const each of processes) {
    expect((await each.append(binding, [record("before")])).kind).toBe("committed")
  }
  const starts = ({ records }: RecordView) =>
    records.flatMap(({ record: saved }) => (saved?.id.startsWith("start") ? [saved.id] : []))
  const answers = await Promise.all(
    processes.map((each, at) =>
      each.appendIf(binding, [record(`start-${at}`)], (view) => starts(view).length === 0),
    ),
  )
  expect(answers.map(({ kind }) => kind).toSorted()).toEqual(["committed", "refused"])
  const saved = await store(file).read(binding)
  expect(saved.kind === "found" && starts(saved.value)).toEqual([
    `start-${answers.findIndex(({ kind }) => kind === "committed")}`,
  ])
})

test("a store that has read its record starts no second one where both files are gone, and makes no directory again", async () => {
  const file = join(temp(), "hosts", "records.jsonl")
  const running = store(file)
  expect((await running.append(binding, [record("one")])).kind).toBe("committed")
  await unlink(file)
  await unlink(`${file}.lock`)
  expect((await running.append(binding, [record("two")])).kind).toBe("unavailable")
  await rm(dirname(file), { recursive: true })
  expect((await running.read(binding)).kind).toBe("unavailable")
  expect((await running.append(binding, [record("two")])).kind).toBe("unavailable")
  expect((await running.ensureMetadata()).kind).toBe("unavailable")
  expect(existsSync(dirname(file))).toBe(false)
  expect(await store(file).read(binding)).toEqual({ kind: "absent" })
  expect((await store(file).append(binding, [record("three")])).kind).toBe("committed")
})

const initialization: HostRecord = {
  format: 1,
  required: true,
  ...binding,
  id: "init-1",
  recordedAt: 1,
  kind: "initialization",
  payload: { firstUpgradedAt: 1, checkpoint: { sources: [] } },
}

for (const [held, bytes] of [
  ["nothing", ""],
  ["the launcher's empty line", "\n"],
  ["a first write that was cut", '{"format":1,"requi'],
  ["an empty line and a first write that was cut", '\n{"format":1,"requi'],
] as const) {
  test(`a record file that holds ${held} is lost: a running store waits, and a start makes it again`, async () => {
    const file = join(temp(), "records.jsonl")
    const running = store(file)
    expect((await running.append(binding, [record("one")])).kind).toBe("committed")
    await writeFile(file, bytes)
    const lost = { kind: "unavailable", lost: true }
    expect(await running.read(binding)).toMatchObject(lost)
    expect(await running.append(binding, [record("two")])).toMatchObject(lost)
    expect(await running.ensureMetadata()).toMatchObject(lost)

    const started = store(file)
    expect(await started.read(binding)).toMatchObject(lost)
    expect(await started.append(binding, [record("two")])).toMatchObject(lost)
    expect(await readFile(file, "utf8")).toBe(bytes)
    expect((await started.recoverLegacyRecords([initialization])).kind).toBe("committed")
    const view = await store(file).read(binding)
    if (view.kind !== "found") throw new Error(JSON.stringify(view))
    expect(view.value.initialization?.firstUpgradedAt).toBe(1)

    await writeFile(file, bytes)
    await unlink(`${file}.lock`)
    expect(await running.read(binding)).toMatchObject(lost)
    const first = store(file)
    expect(await first.read(binding)).toEqual({ kind: "absent" })
    expect((await first.append(binding, [record("three")])).kind).toBe("committed")
    expect((await store(file).read(binding)).kind).toBe("found")
  })
}

test("a record file that holds a whole line is damaged and not lost, and no recovery writes over it", async () => {
  const file = join(temp(), "records.jsonl")
  expect((await store(file).append(binding, [record("one")])).kind).toBe("committed")
  for (const bytes of ["\ndamaged\n", `${JSON.stringify(record("two"))}\n{"format":1,"requi`]) {
    await writeFile(file, bytes)
    const read = await store(file).read(binding)
    expect(read.kind).toBe("unavailable")
    expect(read).toHaveProperty("damaged", true)
    expect(read).not.toHaveProperty("lost")
    expect((await store(file).recoverLegacyRecords([initialization])).kind).toBe("unavailable")
    expect(await readFile(file, "utf8")).toBe(bytes)
  }
})

test("a record that only a newer release can read does not make its file a damaged one", async () => {
  const file = join(temp(), "records.jsonl")
  expect((await store(file).append(binding, [record("one")])).kind).toBe("committed")
  await appendFile(file, `${JSON.stringify({ ...record("two"), format: 2 })}\n`)
  expect(await store(file).read(binding)).toEqual({
    kind: "unavailable",
    reason: "Unsupported required host record semantics",
  })
})

test("a whole record file of another session does not count as a damaged one", async () => {
  const file = join(temp(), "records.jsonl")
  const other = { sessionId: "another-session", journalId: "another-session" }
  const saved = await store(file, undefined, other).append(other, [{ ...record("one"), ...other }])
  expect(saved.kind).toBe("committed")
  expect(await store(file).read(binding)).toEqual({
    kind: "unavailable",
    reason: "Host record belongs to another binding",
  })
})

test("a record that cannot be saved does not make the file a damaged one", async () => {
  const file = join(temp(), "records.jsonl")
  const running = store(file)
  expect((await running.append(binding, [record("one")])).kind).toBe("committed")
  const payload = { consumer: "two", sequence: -1 }
  expect(await running.append(binding, [{ ...record("two"), payload } as HostRecord])).toEqual({
    kind: "unavailable",
    reason: "Invalid relay-position host record",
  })
  expect((await running.append(binding, [record("two")])).kind).toBe("committed")
})

test("metadata is durable before cards and remains identical across instances", async () => {
  const file = join(temp(), "records.jsonl")
  const [first, second] = await Promise.all([
    store(file).ensureMetadata(),
    store(file).ensureMetadata(),
  ])
  expect(first.kind).toBe("found")
  expect(second).toEqual(first)
  expect(await store(file).ensureMetadata()).toEqual(first)
  const raw = await readFile(file, "utf8")
  expect(raw).toContain('"kind":"file-metadata"')
  expect((await store(file).read(binding)).kind).toBe("found")
})

test("preserves unknown optional bytes and other writer suffix while repairing only torn tail", async () => {
  const file = join(temp(), "records.jsonl")
  const a = store(file)
  const b = store(file)
  expect((await a.append(binding, [record("one")])).kind).toBe("committed")
  const optional = ` { "format": 4, "required": false, "sessionId": "session-a", "journalId": "journal-a", "id": "future", "recordedAt": 2, "kind": "future-kind", "payload": { "extra": 7 } }\n`
  await appendFile(file, optional)
  expect((await b.append(binding, [record("two")])).kind).toBe("committed")
  await appendFile(file, '{"uncommitted":')
  expect((await a.read(binding)).kind).toBe("found")
  expect((await a.append(binding, [record("three")])).kind).toBe("committed")
  const raw = await readFile(file, "utf8")
  expect(raw).toContain(optional)
  expect(raw).not.toContain("uncommitted")
  const view = await b.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  expect([...view.value.relayPositions.keys()]).toEqual(["one", "two", "three"])
  const before = await readFile(file, "utf8")
  await appendFile(file, "{complete-corruption}\n")
  expect((await a.append(binding, [record("four")])).kind).toBe("unavailable")
  expect(await readFile(file, "utf8")).toBe(before + "{complete-corruption}\n")
})

test("does not commit an append before exact record prefix confirmation", async () => {
  const file = join(temp(), "records.jsonl")
  const target = createHostFileRecords({
    file,
    binding,
    journal: async () => ({ kind: "found", value: journal }),
    findRow: async () => ({ kind: "absent" }),
    confirmRows: async () => ({ kind: "absent" }),
    confirmRecords: async (prefix) => ({
      kind: "found",
      value: {
        binding,
        journal,
        frontier: {
          kind: "bytes",
          fileId: file,
          startByte: 0,
          endByteExclusive: prefix.endByteExclusive,
          digest: prefix.digest,
        },
        fence: { kind: "keeper", generation: "2", owner: "owner" },
        recordsThrough: { ...prefix, digest: "0".repeat(64) },
      },
    }),
  })
  expect((await target.append(binding, [record("one")])).kind).toBe("unavailable")
  expect((await target.read(binding)).kind).toBe("unavailable")
})

type Child = Pick<Bun.Subprocess, "exitCode" | "signalCode" | "kill" | "exited">

async function reap(children: readonly Child[]) {
  for (const child of children) {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL")
  }
  await Promise.all(children.map((child) => child.exited))
}

test("two appenders wait on the same newly created lock until its owner dies", async () => {
  const file = await restoredFile("initial")
  const initial = await readFile(file, "utf8")
  const source = JSON.stringify(join(import.meta.dir, "host-file-records.ts"))
  const ready = Promise.withResolvers<unknown>()
  const owner = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
    import { withHostFileLock } from ${source};
    await withHostFileLock(${JSON.stringify(file)}, async (lock) => {
      const { dev, ino } = await lock.stat();
      process.send(dev + ":" + ino);
      await Bun.stdin.text();
    });
  `,
    ],
    { stdin: "pipe", stdout: "ignore", stderr: "pipe", ipc: (message) => ready.resolve(message) },
  )
  const children: Child[] = []
  const ownerErrors = new Response(owner.stderr).text()
  try {
    const ownerNode = await settledInRealTime(
      "the owner to acquire the record lock",
      Promise.race([ready.promise, owner.exited]),
    )
    if (typeof ownerNode !== "string")
      throw new Error((await ownerErrors) || `Lock owner exited: ${ownerNode}`)
    const firstLock = await settledInRealTime("the lock's status", stat(`${file}.lock`))
    expect(ownerNode).toBe(nodeOf(firstLock))
    expect(firstLock.size).toBe(0)
    expect(await lockIsHeld(`${file}.lock`, ownerNode)).toBe(true)
    const prefixes = ["a", "b"]
    const contenders = prefixes.map((prefix) => {
      const records = Array.from({ length: 8 }, (_, i) => record(`${prefix}${i}`))
      const blocked = Promise.withResolvers<unknown>()
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          `
      import { fstatSync } from "node:fs";
      import { open } from "node:fs/promises";
      const timers = require("node:timers/promises");
      const delay = timers.setTimeout;
      let openedLock;
      let retries = 0;
      timers.setTimeout = function (...args) {
        if (openedLock !== undefined && ++retries <= 2) {
          if (retries === 2) {
            const { dev, ino } = fstatSync(openedLock.fd);
            process.send({ blockedOn: dev + ":" + ino });
          }
          return Promise.resolve();
        }
        return delay.apply(this, args);
      };
      const { createHostFileRecords } = await import(${source});
      const file = ${JSON.stringify(file)};
      const binding = ${JSON.stringify(binding)};
      const probe = await open(file, "r");
      const handles = Object.getPrototypeOf(probe);
      await probe.close();
      const stat = handles.stat;
      handles.stat = function (...args) {
        openedLock ??= this;
        return stat.apply(this, args);
      };
      const target = createHostFileRecords({
        file, binding, journal: async () => ({kind:"found",value:${JSON.stringify(journal)}}),
        findRow: async () => ({kind:"absent"}), confirmRows: async () => ({kind:"absent"}),
      });
      for (const record of ${JSON.stringify(records)}) {
        const answer = await target.append(binding, [record]);
        if (answer.kind !== "committed") throw new Error(JSON.stringify(answer));
      }
    `,
        ],
        {
          stdin: "ignore",
          stdout: "ignore",
          stderr: "pipe",
          ipc: (message) => blocked.resolve(message),
        },
      )
      children.push(child)
      const finished = Promise.all([child.exited, new Response(child.stderr).text()])
      return { waiting: Promise.race([blocked.promise, finished]), finished }
    })
    expect(
      await settledInRealTime(
        "both appenders to retry and find the lock still held",
        Promise.all(contenders.map(({ waiting }) => waiting)),
      ),
    ).toEqual([{ blockedOn: ownerNode }, { blockedOn: ownerNode }])
    expect(await settledInRealTime("the records", readFile(file, "utf8"))).toBe(initial)
    expect(owner.exitCode).toBeNull()
    owner.kill("SIGKILL")
    await settledInRealTime("the lock owner to exit", owner.exited)
    expect(owner.signalCode).toBe("SIGKILL")
    const finished = await settledInRealTime(
      "both appenders to finish after the owner's death",
      Promise.all(contenders.map(({ finished }) => finished)),
    )
    expect(finished).toEqual([
      [0, ""],
      [0, ""],
    ])
    const lock = `${file}.lock`
    expect(nodeOf(await settledInRealTime("the lock's final status", stat(lock)))).toBe(ownerNode)
    expect(await lockIsHeld(lock, ownerNode)).toBe(false)
    const view = await settledInRealTime(
      "the completed appends to be readable",
      store(file).read(binding),
    )
    if (view.kind !== "found") throw new Error(JSON.stringify(view))
    expect([...view.value.relayPositions.keys()].sort()).toEqual([
      ...prefixes.flatMap((prefix) => Array.from({ length: 8 }, (_, i) => `${prefix}${i}`)),
      "initial",
    ])
  } finally {
    await reap([owner, ...children])
  }
})

test("failed keeper retries retain one physical record and publish no tentative projection", async () => {
  const file = join(temp(), "records.jsonl")
  let failing = false
  const target = createHostFileRecords({
    file,
    binding,
    journal: async () => ({ kind: "found", value: journal }),
    findRow: async () => ({ kind: "absent" }),
    confirmRows: async () => ({ kind: "absent" }),
    async confirmRecords(prefix) {
      if (failing) return { kind: "unavailable", reason: "keeper unavailable" }
      return {
        kind: "found",
        value: {
          binding,
          journal,
          frontier: {
            kind: "bytes",
            fileId: file,
            startByte: 0,
            endByteExclusive: prefix.endByteExclusive,
            digest: prefix.digest,
          },
          fence: { kind: "keeper", generation: "2", owner: "owner" },
          recordsThrough: prefix,
        },
      }
    },
  })
  const initial = await target.ensureMetadata()
  if (initial.kind !== "found") throw new Error(JSON.stringify(initial))
  const oldView = await target.read(binding)
  if (oldView.kind !== "found") throw new Error(JSON.stringify(oldView))
  failing = true
  for (let i = 0; i < 3; i++)
    expect((await target.append(binding, [record("one")])).kind).toBe("unavailable")
  expect((await readFile(file, "utf8")).match(/"id":"one"/g)).toHaveLength(1)
  expect(oldView.value.relayPositions.size).toBe(0)
  failing = false
  expect((await target.append(binding, [record("one")])).kind).toBe("committed")
  expect((await readFile(file, "utf8")).match(/"id":"one"/g)).toHaveLength(1)
  const recovered = await target.read(binding)
  if (recovered.kind !== "found") throw new Error(JSON.stringify(recovered))
  expect(recovered.value.relayPositions.get("one")).toBe(1)
})

test("keeper blank-line fences before metadata and between generations stay readable and confirm exact bytes", async () => {
  const { createHash } = await import("node:crypto")
  const confirmed: { endByteExclusive: number; digest: string }[] = []
  const withKeeper = (file: string) =>
    createHostFileRecords({
      file,
      binding,
      journal: async () => ({ kind: "found", value: journal }),
      findRow: async () => ({ kind: "absent" }),
      confirmRows: async () => ({ kind: "absent" }),
      async confirmRecords(prefix) {
        const bytes = await readFile(file)
        const expected = createHash("sha256")
          .update(bytes.subarray(0, prefix.endByteExclusive))
          .digest("hex")
        expect(prefix.endByteExclusive).toBe(bytes.length)
        expect(prefix.digest).toBe(expected)
        confirmed.push({ endByteExclusive: prefix.endByteExclusive, digest: prefix.digest })
        return {
          kind: "found",
          value: {
            binding,
            journal,
            frontier: {
              kind: "bytes",
              fileId: file,
              startByte: 0,
              endByteExclusive: prefix.endByteExclusive,
              digest: prefix.digest,
            },
            fence: { kind: "keeper", generation: "2", owner: "owner" },
            recordsThrough: prefix,
          },
        }
      },
    })

  const file = join(temp(), "keeper-fenced.jsonl")
  await writeFile(file, "\n")
  const first = withKeeper(file)
  expect(await first.read(binding)).toEqual({ kind: "absent" })
  const meta = await first.ensureMetadata()
  expect(meta.kind).toBe("found")
  expect((await readFile(file, "utf8")).startsWith("\n{")).toBe(true)
  expect((await first.append(binding, [record("gen1")])).kind).toBe("committed")

  await appendFile(file, "\n")
  const replacement = withKeeper(file)
  const afterFence = await replacement.read(binding)
  if (afterFence.kind !== "found") throw new Error(JSON.stringify(afterFence))
  expect(afterFence.value.relayPositions.get("gen1")).toBe(1)
  expect(await replacement.ensureMetadata()).toEqual(meta)
  expect((await replacement.append(binding, [record("gen2")])).kind).toBe("committed")
  expect(confirmed.length).toBeGreaterThanOrEqual(4)

  const legacyFile = join(temp(), "keeper-legacy.jsonl")
  await writeFile(legacyFile, "\n")
  expect((await withKeeper(legacyFile).recoverLegacyRecords([initialization])).kind).toBe(
    "committed",
  )
  expect((await readFile(legacyFile, "utf8")).startsWith("\n{")).toBe(true)

  const corruptFile = join(temp(), "spaces-corrupt.jsonl")
  await writeFile(corruptFile, "   \n")
  expect((await withKeeper(corruptFile).read(binding)).kind).toBe("unavailable")
})

async function heldLock(file: string, steps?: HostFileSteps) {
  const taken = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const step = withHostFileLock(
    file,
    async () => {
      taken.resolve()
      await release.promise
    },
    steps,
  )
  try {
    await settledInRealTime("the lock holder to start", Promise.race([taken.promise, step]))
  } catch (error) {
    release.resolve()
    throw error
  }
  return { step, release: release.resolve }
}

test("the end of a store's steps waits for the one that runs, and no later call makes the directory again", async () => {
  const file = join(temp(), "home", "records.jsonl")
  const steps = hostFileSteps()
  const records = store(file, steps)
  const running = await heldLock(file, steps)
  let hasEnded = false
  const end = steps.end().then(() => {
    hasEnded = true
  })
  try {
    expect((await records.append(binding, [record("late")])).kind).toBe("unavailable")
    await turn()
    expect(hasEnded).toBe(false)
  } finally {
    running.release()
  }
  await end
  await running.step
  await rm(dirname(file), { recursive: true })
  expect((await records.read(binding)).kind).toBe("unavailable")
  expect((await records.ensureMetadata()).kind).toBe("unavailable")
  expect(existsSync(dirname(file))).toBe(false)
})

test("a step waiting on a held lock ends before the lock is released and starts no record", async () => {
  const file = join(temp(), "records.jsonl")
  const steps = hostFileSteps()
  const checking = Promise.withResolvers<void>()
  const other = await heldLock(file)
  const appended = store(file, {
    ...steps,
    check() {
      steps.check()
      checking.resolve()
    },
  }).append(binding, [record("waiting")])
  try {
    await settledInRealTime("the appender to reach the held lock", checking.promise)
    await settledInRealTime("the waiting step to end", steps.end())
    const answer = await settledInRealTime("the blocked append to end", appended)
    expect(answer.kind).toBe("unavailable")
    expect(existsSync(file)).toBe(false)
  } finally {
    other.release()
    await Promise.all([other.step, appended])
  }
  expect(existsSync(file)).toBe(false)
})

const SYNC_HELD = Symbol("a sync is held")

const nodeOf = ({ dev, ino }: { readonly dev: number; readonly ino: number }) => `${dev}:${ino}`

const PATCHED_METHODS = ["sync", "datasync", "write", "truncate"] as const

type PatchedMethods = (typeof PATCHED_METHODS)[number]

async function fileHandles(): Promise<Pick<FileHandle, PatchedMethods>> {
  const probe = await open(import.meta.path, "r")
  await probe.close()
  const handles: object = Object.getPrototypeOf(probe)
  if (!PATCHED_METHODS.every((method) => Object.hasOwn(handles, method)))
    throw new Error(`FileHandle keeps ${PATCHED_METHODS.join(", ")} off its prototype`)
  return handles as Pick<FileHandle, PatchedMethods>
}

type Performed = (file: FileHandle, real: () => Promise<void>) => Promise<void>

interface FileHandleObserver {
  readonly sync: Performed
  readonly beforeWrite: ((file: FileHandle) => (() => void) | undefined) | undefined
  readonly truncate: Performed
}

const performed: Performed = (_file, real) => real()

const fileHandleScope = new AsyncLocalStorage<FileHandleObserver>()
const fileHandleObservers = new Set<FileHandleObserver>()
let restoreFileHandles: (() => void) | undefined

function currentFileHandleObserver() {
  const observer = fileHandleScope.getStore()
  return observer !== undefined && fileHandleObservers.has(observer) ? observer : undefined
}

async function observeFileHandles({
  sync = performed,
  beforeWrite,
  truncate = performed,
}: Partial<FileHandleObserver>) {
  const handles = await fileHandles()
  if (restoreFileHandles === undefined) {
    const real = {
      sync: handles.sync,
      datasync: handles.datasync,
      write: handles.write,
      truncate: handles.truncate,
    }
    for (const method of ["sync", "datasync"] as const) {
      handles[method] = function (this: FileHandle) {
        const observer = currentFileHandleObserver()
        const perform = () => real[method].call(this)
        return observer === undefined ? perform() : observer.sync(this, perform)
      }
    }
    handles.truncate = function (this: FileHandle, length?: number) {
      const observer = currentFileHandleObserver()
      const perform = () => real.truncate.call(this, length)
      return observer === undefined ? perform() : observer.truncate(this, perform)
    }
    handles.write = new Proxy(real.write, {
      apply(method, handle: FileHandle, args) {
        const beforeWrite = currentFileHandleObserver()?.beforeWrite
        if (beforeWrite === undefined) return Reflect.apply(method, handle, args)
        try {
          const written = beforeWrite(handle)
          const result: Promise<unknown> = Reflect.apply(method, handle, args)
          return written === undefined
            ? result
            : result.then((value) => {
                written()
                return value
              })
        } catch (error) {
          return Promise.reject(error)
        }
      },
    })
    restoreFileHandles = () => {
      Object.assign(handles, real)
    }
  }
  const observer: FileHandleObserver = { sync, beforeWrite, truncate }
  fileHandleObservers.add(observer)
  return {
    run: <T>(work: () => T): T => fileHandleScope.run(observer, work),
    restore() {
      if (fileHandleObservers.delete(observer) && fileHandleObservers.size === 0) {
        restoreFileHandles?.()
        restoreFileHandles = undefined
      }
    },
  }
}

interface FailingHooks {
  readonly run: <T>(work: () => T) => T
  readonly restore: () => void
  readonly failed: () => readonly string[]
}

async function failSyncs(
  reason: string,
  fails: (stamp: Stats) => boolean,
  observer: Pick<Partial<FileHandleObserver>, "beforeWrite" | "truncate"> = {},
): Promise<FailingHooks> {
  const failed: string[] = []
  const hooks = await observeFileHandles({
    ...observer,
    async sync(handle, sync) {
      const stamp = fstatSync(handle.fd)
      if (!fails(stamp)) return await sync()
      failed.push(nodeOf(stamp))
      throw new Error(reason)
    },
  })
  return { ...hooks, failed: () => [...failed] }
}

const syncOf = (path: string) => (stamp: Stats) => {
  const expected = statSync(path, { throwIfNoEntry: false })
  return expected !== undefined && nodeOf(stamp) === nodeOf(expected)
}

const markSyncOf = (file: string) => (stamp: Stats) =>
  stamp.size !== 0 && syncOf(`${file}.lock`)(stamp)

async function failMarkWrite(file: string, reason: string): Promise<FailingHooks> {
  const failed: string[] = []
  const hooks = await observeFileHandles({
    beforeWrite(handle) {
      const lock = nodeOf(statSync(`${file}.lock`))
      if (nodeOf(fstatSync(handle.fd)) !== lock) return
      expect(writeSync(handle.fd, "init", 0)).toBe(4)
      failed.push(lock)
      throw new Error(reason)
    },
  })
  return { ...hooks, failed: () => [...failed] }
}

async function lockIsHeld(path: string, node: string): Promise<boolean> {
  const flock = { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 } as const
  const errno = { args: [], returns: FFIType.ptr } as const
  await using probe = await open(
    path,
    constants.O_RDWR | constants.O_NONBLOCK | constants.O_NOFOLLOW,
  )
  expect(nodeOf(fstatSync(probe.fd))).toBe(node)
  const libc =
    process.platform === "darwin"
      ? dlopen("/usr/lib/libSystem.B.dylib", { flock, __error: errno })
      : dlopen("libc.so.6", { flock, __errno_location: errno })
  try {
    if (libc.symbols.flock(probe.fd, 2 | 4) === 0) return false
    const pointer =
      "__error" in libc.symbols ? libc.symbols.__error() : libc.symbols.__errno_location()
    if (pointer === null) throw new Error("Could not read the lock probe's errno")
    const code = ffiRead.i32(pointer)
    if (code !== osConstants.errno.EWOULDBLOCK)
      throw new Error(`Nonblocking lock probe failed with errno ${code}`)
    return true
  } finally {
    libc.close()
  }
}

async function expectOneFailure(
  hooks: FailingHooks,
  work: () => Promise<unknown>,
  expected: {
    readonly reason: string
    readonly path: string
    readonly confirmed: () => readonly number[]
  },
) {
  try {
    const answer = await hooks.run(work)
    expect({ failed: hooks.failed(), answer, confirmed: expected.confirmed() }).toEqual({
      failed: [nodeOf(await stat(expected.path))],
      answer: { kind: "unavailable", reason: expected.reason },
      confirmed: [],
    })
  } finally {
    hooks.restore()
  }
}

interface HeldSync {
  readonly node: string
  readonly lockSize: number | undefined
  readonly fileSize: number | undefined
  readonly fileNode: string | undefined
  readonly written: readonly WriteObservation[]
}

interface WriteObservation {
  readonly node: string
  readonly fileSize: number | undefined
  readonly synced: readonly HeldSync[]
}

interface SyncsAtAnswer {
  readonly running: number
  readonly synced: readonly HeldSync[]
}

async function holdSyncs(file: string) {
  const statOf = (path: string) => statSync(path, { throwIfNoEntry: false })
  const sizeOf = (path: string) => statOf(path)?.size
  const gates: (() => void)[] = []
  const seen: HeldSync[] = []
  const synced: HeldSync[] = []
  const writes: WriteObservation[] = []
  const written: WriteObservation[] = []
  const pending = new Set<Promise<void>>()
  const started = new Set<Promise<unknown>>()
  let holding = true
  let waiter = Promise.withResolvers<typeof SYNC_HELD>()
  const hooks = await observeFileHandles({
    sync(handle, sync) {
      const work = (async () => {
        const records = statOf(file)
        const held = {
          node: nodeOf(fstatSync(handle.fd)),
          lockSize: sizeOf(`${file}.lock`),
          fileSize: records?.size,
          fileNode: records === undefined ? undefined : nodeOf(records),
          written: [...written],
        }
        const gate = holding ? Promise.withResolvers<void>() : undefined
        seen.push(held)
        if (gate !== undefined) {
          gates.push(gate.resolve)
          waiter.resolve(SYNC_HELD)
          await gate.promise
        }
        await sync()
        synced.push(held)
      })()
      pending.add(work)
      return work.finally(() => {
        pending.delete(work)
      })
    },
    beforeWrite(handle) {
      const write = {
        node: nodeOf(fstatSync(handle.fd)),
        fileSize: sizeOf(file),
        synced: [...synced],
      }
      writes.push(write)
      return () => written.push(write)
    },
  })
  const firstOf = <T>(work: Promise<T>) => {
    started.add(work)
    return settledInRealTime(
      "a file sync or the record operation to finish",
      Promise.race([work, waiter.promise]),
    )
  }
  const snapshot = (): SyncsAtAnswer => ({ running: pending.size, synced: [...synced] })
  return {
    seen: seen as readonly HeldSync[],
    writes: writes as readonly WriteObservation[],
    answered: (work: Promise<unknown>) => work.then(snapshot, snapshot),
    snapshot,
    run: hooks.run,
    firstOf,
    async releaseAll<T>(work: Promise<T>): Promise<T> {
      while ((await firstOf(work)) === SYNC_HELD) {
        const release = gates.shift()
        if (gates.length === 0) waiter = Promise.withResolvers()
        release?.()
      }
      return await work
    },
    async restore() {
      holding = false
      for (const go of gates.splice(0)) go()
      try {
        await settledInRealTime("the record operations to finish", Promise.allSettled(started))
        while (pending.size !== 0) {
          await settledInRealTime("the released file syncs to finish", Promise.allSettled(pending))
        }
      } finally {
        hooks.restore()
      }
    },
  }
}

function keeperStore(file: string, asked?: (prefix: RecordPrefixReference) => Promise<void>) {
  const confirmed: number[] = []
  const target = createHostFileRecords({
    file,
    binding,
    journal: async () => ({ kind: "found", value: journal }),
    findRow: async () => ({ kind: "absent" }),
    confirmRows: async () => ({ kind: "absent" }),
    async confirmRecords(prefix) {
      confirmed.push(prefix.endByteExclusive)
      await asked?.(prefix)
      return {
        kind: "found",
        value: {
          binding,
          journal,
          frontier: {
            kind: "bytes",
            fileId: file,
            startByte: 0,
            endByteExclusive: prefix.endByteExclusive,
            digest: prefix.digest,
          },
          fence: { kind: "keeper", generation: "2", owner: "owner" },
          recordsThrough: prefix,
        },
      }
    },
  })
  return { target, confirmed }
}

const MARKED = "initialized\n".length

async function expectMarkSyncedBeforeAnswer(
  atAnswer: Promise<SyncsAtAnswer>,
  lock: string,
  writes: readonly WriteObservation[],
) {
  const mark = writes.find(({ node }) => node === lock)
  if (mark === undefined) throw new Error("The lock's mark was never written")
  const { running, synced } = await atAnswer
  expect(running).toBe(0)
  expect(
    synced.some(
      ({ node, lockSize, written }) =>
        node === lock && lockSize === MARKED && written.includes(mark),
    ),
  ).toBe(true)
  return synced
}

function expectSyncsBeforeMark(
  writes: readonly WriteObservation[],
  {
    records,
    directory,
    lock,
    lockSize = 0,
  }: {
    readonly records: string
    readonly directory: string
    readonly lock: string
    readonly lockSize?: number
  },
) {
  const marks = writes.filter(({ node }) => node === lock)
  const [mark] = marks
  if (mark === undefined || marks.length !== 1)
    throw new Error(`The lock was written ${marks.length} times, not once`)
  const { fileSize, synced } = mark
  expect(fileSize).toBeGreaterThan(0)
  expect(synced.some((sync) => sync.node === records && sync.fileSize === fileSize)).toBe(true)
  expect(
    synced.some(
      (sync) => sync.node === directory && sync.fileNode === records && sync.lockSize === lockSize,
    ),
  ).toBe(true)
  return fileSize
}

async function expectStartToSyncMark(file: string) {
  const original = await readFile(file, "utf8")
  const syncs = await holdSyncs(file)
  try {
    const reading = syncs.run(() => store(file).read(binding))
    const atAnswer = syncs.answered(reading)
    const found = await syncs.releaseAll(reading)
    if (found.kind !== "found") throw new Error(JSON.stringify(found))
    expect(await readFile(file, "utf8")).toBe(original)
    expect(await readFile(`${file}.lock`, "utf8")).toBe("initialized\n")
    const lock = nodeOf(await stat(`${file}.lock`))
    expectSyncsBeforeMark(syncs.writes, {
      records: nodeOf(await stat(file)),
      directory: nodeOf(await stat(dirname(file))),
      lock,
    })
    await expectMarkSyncedBeforeAnswer(atAnswer, lock, syncs.writes)
    expect(syncs.seen.filter(({ node, lockSize }) => node === lock && lockSize === 0)).toEqual([])
    return found.value
  } finally {
    await syncs.restore()
  }
}

test("the file handle seam sees only the syncs run inside its own scope", async () => {
  await using unrelated = await open(join(temp(), "unrelated"), "w")
  const syncs = await holdSyncs(join(temp(), "records.jsonl"))
  let unrelatedSyncs = 0
  try {
    const unrelatedObserver = await observeFileHandles({
      async sync() {
        unrelatedSyncs += 1
      },
    })
    try {
      expect(await syncs.firstOf(unrelated.sync().then(() => "synced"))).toBe("synced")
      expect(unrelatedSyncs).toBe(0)
      expect(
        await syncs.firstOf(unrelatedObserver.run(() => unrelated.datasync()).then(() => "synced")),
      ).toBe("synced")
      expect(unrelatedSyncs).toBe(1)
      expect(syncs.seen).toEqual([])
    } finally {
      unrelatedObserver.restore()
    }
    const dataSync = syncs.run(() => unrelated.datasync())
    expect(await syncs.firstOf(dataSync)).toBe(SYNC_HELD)
    await syncs.releaseAll(dataSync)
    expect(syncs.snapshot().synced.map(({ node }) => node)).toEqual([
      nodeOf(await unrelated.stat()),
    ])
  } finally {
    await syncs.restore()
  }
})

test("opening an empty store and taking its journal lock do not wait for syncs, and appends sync before confirmation", async () => {
  const file = join(temp(), "home", "records.jsonl")
  const atConfirmation: { readonly running: number; readonly covered: boolean }[] = []
  const syncs = await holdSyncs(file)
  const { target, confirmed } = keeperStore(file, async (prefix) => {
    const { running, synced: done } = syncs.snapshot()
    const records = nodeOf(await stat(file))
    atConfirmation.push({
      running,
      covered: done.some(
        ({ node, fileSize }) => node === records && fileSize === prefix.endByteExclusive,
      ),
    })
  })
  try {
    expect(await syncs.firstOf(syncs.run(() => target.read(binding)))).toEqual({ kind: "absent" })
    expect(
      await syncs.firstOf(
        syncs.run(() => withHostFileLock(`${file}.journal`, async () => "taken")),
      ),
    ).toBe("taken")
    const lockStat = await stat(`${file}.lock`)
    expect(lockStat.size).toBe(0)
    const lock = nodeOf(lockStat)
    const journalLock = await stat(`${file}.journal.lock`)
    expect(journalLock.size).toBe(0)
    expect(syncs.seen).toEqual([])
    for (const id of ["first", "second"]) {
      const before = confirmed.length
      const appended = syncs.run(() => target.append(binding, [record(id)]))
      const atAnswer = syncs.answered(appended)
      const answer = await syncs.releaseAll(appended)
      const { size } = await stat(file)
      expect(answer).toMatchObject({
        kind: "committed",
        receipt: { fence: { kind: "keeper" }, recordsThrough: { endByteExclusive: size } },
      })
      expect(confirmed.slice(before)).toEqual([size])
      expect(await readFile(file, "utf8")).toContain(`${JSON.stringify(record(id))}\n`)
      const records = nodeOf(await stat(file))
      const synced = await expectMarkSyncedBeforeAnswer(atAnswer, lock, syncs.writes)
      expect(
        synced.filter(({ node }) => node === records).map(({ fileSize }) => fileSize),
      ).toContain(size)
    }
    const records = nodeOf(await stat(file))
    const directory = nodeOf(await stat(dirname(file)))
    expectSyncsBeforeMark(syncs.writes, { records, directory, lock })
    expect(
      syncs.seen.filter(
        ({ node, lockSize, fileSize }) =>
          node === nodeOf(journalLock) ||
          (node === lock && lockSize === 0) ||
          (node === directory && fileSize === undefined),
      ),
    ).toEqual([])
    expect(atConfirmation).toEqual([
      { running: 0, covered: true },
      { running: 0, covered: true },
    ])
  } finally {
    await syncs.restore()
  }
})

test("opening a missing, blank-line or marked store and taking its journal lock issue no lock or directory syncs", async () => {
  const file = join(temp(), "records.jsonl")
  const missing = join(temp(), "home", "records.jsonl")
  const marked = join(temp(), "records.jsonl")
  await writeFile(file, "\n")
  expect((await store(marked).append(binding, [record("one")])).kind).toBe("committed")
  const source = JSON.stringify(join(import.meta.dir, "host-file-records.ts"))
  const child = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
      import { fstatSync, statSync, writeSync } from "node:fs";
      import { open } from "node:fs/promises";
      import { createHostFileRecords, withHostFileLock } from ${source};
      const { file, missing, marked, binding, journal } = ${JSON.stringify({ file, missing, marked, binding, journal })};
      const records = new Set([file, marked].map((path) => {
        const { dev, ino } = statSync(path);
        return dev + ":" + ino;
      }));
      const probe = await open(file, "r");
      const handles = Object.getPrototypeOf(probe);
      await probe.close();
      const unexpected = [];
      let recordSyncs = 0;
      for (const method of ["sync", "datasync"]) {
        const perform = handles[method];
        handles[method] = function () {
          if (this.fd >= 0) {
            const stamp = fstatSync(this.fd);
            if (records.has(stamp.dev + ":" + stamp.ino)) {
              recordSyncs += 1;
              return perform.call(this);
            }
            unexpected.push(stamp.isDirectory() ? "directory" : "file");
          } else {
            unexpected.push("closed file");
          }
          return Promise.resolve();
        };
      }
      const outcomes = [];
      for (const path of [missing, file, marked]) {
        const target = createHostFileRecords({
          file: path, binding, journal: async () => ({kind:"found",value:journal}),
          findRow: async () => ({kind:"absent"}), confirmRows: async () => ({kind:"absent"}),
        });
        outcomes.push((await target.read(binding)).kind);
        outcomes.push(await withHostFileLock(path + ".journal", async () => "taken"));
      }
      process.once("exit", () => writeSync(1, JSON.stringify({ outcomes, unexpected, recordSyncs })));
      `,
    ],
    { stdin: "ignore", stdout: "pipe", stderr: "pipe" },
  )
  try {
    const [code, output, errors] = await settledInRealTime(
      "the startup child to exit and report its syncs",
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]),
    )
    if (code !== 0) throw new Error(errors || `Startup probe exited: ${code}`)
    expect(JSON.parse(output)).toEqual({
      outcomes: ["absent", "taken", "absent", "taken", "found", "taken"],
      unexpected: [],
      recordSyncs: 2,
    })
  } finally {
    await reap([child])
  }
  for (const path of [missing, file]) expect((await stat(`${path}.lock`)).size).toBe(0)
  expect(await readFile(`${marked}.lock`, "utf8")).toBe("initialized\n")
  for (const path of [missing, file, marked]) {
    expect((await stat(`${path}.journal.lock`)).size).toBe(0)
  }
  expect(await readFile(file, "utf8")).toBe("\n")
})

test("a restored store whose lock is a symbolic link is unavailable and writes nothing through the link", async () => {
  const file = await restoredFile("one")
  const sentinel = join(temp(), "sentinel")
  await writeFile(sentinel, "")
  await symlink(sentinel, `${file}.lock`)
  expect((await store(file).read(binding)).kind).toBe("unavailable")
  expect(await readFile(sentinel, "utf8")).toBe("")
})

test("an append whose sync of its records fails is not committed, its keeper is not asked, a new store does not read its bytes before they are synced, and the mark stays", async () => {
  const file = join(temp(), "records.jsonl")
  const lock = `${file}.lock`
  const { target, confirmed } = keeperStore(file)
  expect((await target.append(binding, [record("first")])).kind).toBe("committed")
  const saved = await stat(file)
  const marked = nodeOf(await stat(lock))
  const before = confirmed.length
  await expectOneFailure(
    await failSyncs(
      "injected append sync failure",
      (stamp) => nodeOf(stamp) === nodeOf(saved) && stamp.size !== saved.size,
    ),
    () => target.append(binding, [record("second")]),
    {
      reason: "injected append sync failure",
      path: file,
      confirmed: () => confirmed.slice(before),
    },
  )
  expect(await readFile(file, "utf8")).toContain(`${JSON.stringify(record("second"))}\n`)
  const reader = keeperStore(file)
  await expectOneFailure(
    await failSyncs("injected read sync failure", (stamp) => nodeOf(stamp) === nodeOf(saved)),
    () => reader.target.read(binding),
    { reason: "injected read sync failure", path: file, confirmed: () => reader.confirmed },
  )
  expect(nodeOf(await stat(lock))).toBe(marked)
  expect(await readFile(lock, "utf8")).toBe("initialized\n")
})

async function startFile(
  start:
    | "a first append"
    | "a blank-line placeholder"
    | "a restored file"
    | "a blank-line placeholder beside a durable mark"
    | "a deleted record file beside a durable mark",
): Promise<string> {
  if (start === "a restored file") return await restoredFile("one")
  const file = join(temp(), "records.jsonl")
  switch (start) {
    case "a first append":
      return file
    case "a blank-line placeholder":
      await writeFile(file, "\n")
      return file
    case "a blank-line placeholder beside a durable mark":
    case "a deleted record file beside a durable mark":
      expect((await store(file).append(binding, [record("one")])).kind).toBe("committed")
      if (start === "a deleted record file beside a durable mark") await unlink(file)
      else await writeFile(file, "\n")
      return file
  }
}

test.each([
  ["sync of its metadata", (file: string) => file],
  ["sync of its directory", dirname],
  ["sync of its placeholder directory", dirname],
  ["sync of its mark", (file: string) => `${file}.lock`],
  ["write of its mark", (file: string) => `${file}.lock`],
  ["sync of its append", (file: string) => file],
] as const)(
  "a first append whose %s fails returns unavailable and skips keeper confirmation",
  async (failing, pathOf) => {
    const file = await startFile(
      failing === "sync of its placeholder directory"
        ? "a blank-line placeholder"
        : "a first append",
    )
    const { target, confirmed } = keeperStore(file)
    const first = record("first")
    const reason = `injected failure during ${failing}`
    await expectOneFailure(
      failing === "write of its mark"
        ? await failMarkWrite(file, reason)
        : await failSyncs(reason, (stamp) => {
            if (!syncOf(pathOf(file))(stamp)) return false
            if (failing === "sync of its mark") return stamp.size !== 0
            if (stamp.isDirectory()) return true
            return (
              readFileSync(file, "utf8").includes(`${JSON.stringify(first)}\n`) ===
              (failing === "sync of its append")
            )
          }),
      () => target.append(binding, [first]),
      { reason, path: pathOf(file), confirmed: () => confirmed },
    )
    if (failing !== "sync of its append") {
      expect((await stat(`${file}.lock`)).size).toBe(0)
      expect((await expectStartToSyncMark(file)).relayPositions.size).toBe(0)
    }
  },
)

test("a record file found without its lock, as a launcher restores it, is marked only after the syncs of its records and its directory end, and is found only once that mark is synced", async () => {
  const found = await expectStartToSyncMark(await restoredFile("one"))
  expect(found.relayPositions.get("one")).toBe(1)
})

test.each([
  ["a first append", "a blank-line placeholder"],
  ["a first append", "a restored file"],
  ["a legacy recovery", "a blank-line placeholder"],
  ["a legacy recovery", "a deleted record file beside a durable mark"],
] as const)(
  "%s into %s marks the lock only after the syncs of its records and its directory end",
  async (operation, start) => {
    const file = await startFile(start)
    const syncs = await holdSyncs(file)
    const atConfirmation: { readonly running: number; readonly covered: boolean }[] = []
    const { target, confirmed } = keeperStore(file, async (prefix) => {
      const { running, synced } = syncs.snapshot()
      const records = nodeOf(await stat(file))
      atConfirmation.push({
        running,
        covered: synced.some(
          ({ node, fileSize }) => node === records && fileSize === prefix.endByteExclusive,
        ),
      })
    })
    try {
      const working = syncs.run(() =>
        operation === "a legacy recovery"
          ? target.recoverLegacyRecords([initialization])
          : target.append(binding, [record("two")]),
      )
      const atAnswer = syncs.answered(working)
      expect((await syncs.releaseAll(working)).kind).toBe("committed")
      const records = await stat(file)
      expect(confirmed).toEqual([records.size])
      expect(atConfirmation).toEqual([{ running: 0, covered: true }])
      const lock = nodeOf(await stat(`${file}.lock`))
      const sizeAtMark = expectSyncsBeforeMark(syncs.writes, {
        records: nodeOf(records),
        directory: nodeOf(await stat(dirname(file))),
        lock,
        lockSize: start === "a deleted record file beside a durable mark" ? MARKED : 0,
      })
      if (operation === "a legacy recovery") {
        expect(sizeAtMark).toBe(records.size)
        expect(await readFile(file, "utf8")).toContain(`${JSON.stringify(initialization)}\n`)
      }
      await expectMarkSyncedBeforeAnswer(atAnswer, lock, syncs.writes)
      expect(syncs.seen.filter(({ node, lockSize }) => node === lock && lockSize === 0)).toEqual([])
    } finally {
      await syncs.restore()
    }
  },
)

test.each([
  ["sync of its records", (file: string) => file, "read"],
  ["sync of its records before an append", (file: string) => file, "append"],
  ["sync of its directory", dirname, "read"],
  ["sync of its directory before an append", dirname, "append"],
  ["sync of its mark", (file: string) => `${file}.lock`, "read"],
  ["sync of its mark before an append", (file: string) => `${file}.lock`, "append"],
  ["write of its mark", (file: string) => `${file}.lock`, "read"],
  ["write of its mark before an append", (file: string) => `${file}.lock`, "append"],
] as const)(
  "a restored file whose %s fails is unavailable and left unmarked, its keeper is not asked, and the next start syncs its mark",
  async (failing, pathOf, operation) => {
    const file = await restoredFile("one")
    const original = await readFile(file, "utf8")
    const { target, confirmed } = keeperStore(file)
    const reason = `injected failure during ${failing}`
    const faultPath = pathOf(file)
    await expectOneFailure(
      failing === "write of its mark" || failing === "write of its mark before an append"
        ? await failMarkWrite(file, reason)
        : await failSyncs(
            reason,
            faultPath === `${file}.lock` ? markSyncOf(file) : syncOf(faultPath),
          ),
      () =>
        operation === "append" ? target.append(binding, [record("two")]) : target.read(binding),
      { reason, path: faultPath, confirmed: () => confirmed },
    )
    expect((await stat(`${file}.lock`)).size).toBe(0)
    expect(await readFile(file, "utf8")).toBe(original)
    const retried = await expectStartToSyncMark(file)
    expect(retried.relayPositions.get("one")).toBe(1)
  },
)

test.each([
  ["a blank-line placeholder beside a durable mark", "sync of the mark", "keeps its durable mark"],
  ["a blank-line placeholder beside a durable mark", "write of the mark", "keeps its durable mark"],
  ["a deleted record file beside a durable mark", "sync of the records", "keeps its durable mark"],
  [
    "a deleted record file beside a durable mark",
    "sync of the directory",
    "keeps its durable mark",
  ],
  ["a blank-line placeholder", "sync of the records", "leaves its lock empty"],
  ["a blank-line placeholder", "sync of the mark", "leaves its lock empty"],
  ["a blank-line placeholder", "write of the mark", "leaves its lock empty"],
] as const)("a recovery into %s whose %s fails %s", async (start, failing, outcome) => {
  const file = await startFile(start)
  const { target, confirmed } = keeperStore(file)
  const lock = `${file}.lock`
  const prefixFault = failing === "sync of the records" || failing === "sync of the directory"
  const faultPath = prefixFault ? (failing === "sync of the records" ? file : dirname(file)) : lock
  const imported = `${JSON.stringify(initialization)}\n`
  let markWriteStarted = false
  const reason = `injected failure during ${failing}`
  await expectOneFailure(
    failing === "write of the mark"
      ? await failMarkWrite(file, reason)
      : await failSyncs(
          reason,
          (stamp) => {
            if (!syncOf(faultPath)(stamp)) return false
            if (!prefixFault) return stamp.size !== 0
            return existsSync(file) && readFileSync(file, "utf8").includes(imported)
          },
          {
            beforeWrite(handle) {
              if (nodeOf(fstatSync(handle.fd)) === nodeOf(statSync(lock))) markWriteStarted = true
            },
          },
        ),
    () => target.recoverLegacyRecords([initialization]),
    {
      reason,
      path: faultPath,
      confirmed: () => confirmed,
    },
  )
  if (prefixFault) expect(markWriteStarted).toBe(false)
  if (outcome === "keeps its durable mark") {
    expect(await readFile(lock, "utf8")).toBe("initialized\n")
    await writeFile(file, "\n")
    expect(await store(file).read(binding)).toMatchObject({ kind: "unavailable", lost: true })
  } else {
    expect((await stat(lock)).size).toBe(0)
    expect((await expectStartToSyncMark(file)).initialization?.firstUpgradedAt).toBe(1)
  }
})

test.each([
  "a restored file",
  "a first append",
  "a legacy recovery into a blank-line placeholder",
] as const)(
  "%s whose mark sync and the clearing of that mark both fail reports both failures, and tries the clearing under its lock",
  async (start) => {
    const recovery = start === "a legacy recovery into a blank-line placeholder"
    const file = await startFile(recovery ? "a blank-line placeholder" : start)
    const { target, confirmed } = keeperStore(file)
    const syncReason = "injected failure during sync of its mark"
    const clearReason = "injected failure during clearing of its mark"
    const heldAtClearing: boolean[] = []
    await expectOneFailure(
      await failSyncs(syncReason, markSyncOf(file), {
        async truncate(handle, truncate) {
          const node = nodeOf(fstatSync(handle.fd))
          if (node !== nodeOf(statSync(`${file}.lock`))) return await truncate()
          heldAtClearing.push(await lockIsHeld(`${file}.lock`, node))
          throw new Error(clearReason)
        },
      }),
      () => {
        if (recovery) return target.recoverLegacyRecords([initialization])
        return start === "a restored file"
          ? target.read(binding)
          : target.append(binding, [record("first")])
      },
      {
        reason: `${syncReason}; the records mark was not cleared: ${clearReason}`,
        path: `${file}.lock`,
        confirmed: () => confirmed,
      },
    )
    expect(heldAtClearing).toEqual([true])
  },
)

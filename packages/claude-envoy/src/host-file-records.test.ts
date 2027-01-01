import { expect, test } from "bun:test"
import { AsyncLocalStorage } from "node:async_hooks"
import { existsSync, fstatSync, readFileSync, type Stats, statSync } from "node:fs"
import {
  appendFile,
  type FileHandle,
  open,
  readFile,
  rename,
  rm,
  stat,
  unlink,
  writeFile,
} from "node:fs/promises"
import { dirname, join } from "node:path"
import type {
  HostRecord,
  RecordPrefixReference,
  RecordView,
} from "@legion/envoy-client/host/records"
import { settledInRealTime, turn } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  createHostFileRecords,
  type HostFileSteps,
  hostFileSteps,
  withHostFileLock,
} from "./host-file-records"

const temp = temporaryDirectories("host-file-records-")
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
  const children: Pick<typeof owner, "exitCode" | "signalCode" | "kill" | "exited">[] = []
  const ownerErrors = new Response(owner.stderr).text()
  try {
    const ownerNode = await settledInRealTime(
      "the owner to acquire the record lock",
      Promise.race([ready.promise, owner.exited]),
    )
    if (typeof ownerNode !== "string")
      throw new Error((await ownerErrors) || `Lock owner exited: ${ownerNode}`)
    const firstLock = await stat(`${file}.lock`)
    expect(ownerNode).toBe(nodeOf(firstLock))
    expect(firstLock.size).toBe(0)
    const contenders = ["a", "b"].map((prefix) => {
      const blocked = Promise.withResolvers<unknown>()
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          `
      import { fstatSync } from "node:fs";
      import { open } from "node:fs/promises";
      import { createHostFileRecords } from ${source};
      const file = ${JSON.stringify(file)};
      const binding=${JSON.stringify(binding)};
      let firstAppendChecks = 0;
      let firstAppend = true;
      const probe = await open(file, "r");
      const handles = Object.getPrototypeOf(probe);
      await probe.close();
      const stat = handles.stat;
      let firstLock;
      handles.stat = function (...args) {
        if (firstAppend && firstAppendChecks === 0) firstLock = this;
        return stat.apply(this, args);
      };
      const steps = {
        run: (work) => work(),
        check: () => {
          if (!firstAppend || ++firstAppendChecks !== 3) return;
          const { dev, ino } = fstatSync(firstLock.fd);
          process.send({ blockedOn: dev + ":" + ino });
        },
        end: async () => {},
      };
      const target=createHostFileRecords({file,binding,journal:async()=>({kind:"found",value:${JSON.stringify(journal)}}),findRow:async()=>({kind:"absent"}),confirmRows:async()=>({kind:"absent"}),steps});
      for(let i=0;i<8;i++){
        const answer=await target.append(binding,[{format:1,required:true,...binding,id:${JSON.stringify(prefix)}+i,recordedAt:1,kind:"relay-position",payload:{consumer:${JSON.stringify(prefix)}+i,sequence:1}}]);
        if(answer.kind!=="committed") throw new Error(JSON.stringify(answer));
        if (firstAppend && firstAppendChecks < 3) process.send("committed before waiting");
        firstAppend = false;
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
        "both appenders to reach the lock retry",
        Promise.all(contenders.map(({ waiting }) => waiting)),
      ),
    ).toEqual([{ blockedOn: ownerNode }, { blockedOn: ownerNode }])
    expect(await readFile(file, "utf8")).toBe(initial)
    expect(owner.exitCode).toBeNull()
    owner.kill("SIGKILL")
    await settledInRealTime("the lock owner to exit", owner.exited)
    expect(owner.signalCode).toBe("SIGKILL")
    expect(
      await settledInRealTime(
        "both appenders to finish after the owner's death",
        Promise.all(contenders.map(({ finished }) => finished)),
      ),
    ).toEqual([
      [0, ""],
      [0, ""],
    ])
    expect(nodeOf(await stat(`${file}.lock`))).toBe(ownerNode)
    const view = await store(file).read(binding)
    if (view.kind !== "found") throw new Error(JSON.stringify(view))
    expect(view.value.relayPositions.size).toBe(17)
    expect([...view.value.relayPositions.keys()].sort()).toEqual(
      [
        "initial",
        ...Array.from({ length: 8 }, (_, i) => `a${i}`),
        ...Array.from({ length: 8 }, (_, i) => `b${i}`),
      ].sort(),
    )
  } finally {
    const spawned = [owner, ...children]
    for (const child of spawned) {
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL")
    }
    await Promise.all(spawned.map((child) => child.exited))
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
  await taken.promise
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
  expect((await records.append(binding, [record("late")])).kind).toBe("unavailable")
  await turn()
  expect(hasEnded).toBe(false)
  running.release()
  await end
  await running.step
  await rm(dirname(file), { recursive: true })
  expect((await records.read(binding)).kind).toBe("unavailable")
  expect((await records.ensureMetadata()).kind).toBe("unavailable")
  expect(existsSync(dirname(file))).toBe(false)
})

test("a step that waits for another process's lock starts no record once the steps have ended", async () => {
  const file = join(temp(), "records.jsonl")
  const steps = hostFileSteps()
  const other = await heldLock(file)
  const appended = store(file, steps).append(binding, [record("waiting")])
  await turn()
  await steps.end()
  other.release()
  await other.step
  expect((await appended).kind).toBe("unavailable")
  expect(existsSync(file)).toBe(false)
})

const SYNC_HELD = Symbol("a sync is held")

const nodeOf = ({ dev, ino }: { readonly dev: number; readonly ino: number }) => `${dev}:${ino}`

async function fileHandles(): Promise<Pick<FileHandle, "sync" | "write">> {
  const probe = await open(import.meta.path, "r")
  await probe.close()
  const handles: object = Object.getPrototypeOf(probe)
  if (!Object.hasOwn(handles, "sync") || !Object.hasOwn(handles, "write"))
    throw new Error("FileHandle keeps sync or write off its prototype")
  return handles as Pick<FileHandle, "sync" | "write">
}

interface FileHandleObserver {
  readonly sync: (file: FileHandle, real: () => Promise<void>) => Promise<void>
  readonly beforeWrite: ((file: FileHandle) => void) | undefined
}

const fileHandleScope = new AsyncLocalStorage<FileHandleObserver>()
const fileHandleObservers = new Set<FileHandleObserver>()
let restoreFileHandles: (() => void) | undefined

function currentFileHandleObserver() {
  const observer = fileHandleScope.getStore()
  return observer !== undefined && fileHandleObservers.has(observer) ? observer : undefined
}

async function observeFileHandles(
  sync: FileHandleObserver["sync"],
  beforeWrite?: FileHandleObserver["beforeWrite"],
) {
  const handles = await fileHandles()
  if (restoreFileHandles === undefined) {
    const realSync = handles.sync
    const realWrite = handles.write
    handles.sync = function (this: FileHandle) {
      const observer = currentFileHandleObserver()
      const perform = () => realSync.call(this)
      return observer === undefined ? perform() : observer.sync(this, perform)
    }
    handles.write = new Proxy(realWrite, {
      apply(method, handle: FileHandle, args) {
        currentFileHandleObserver()?.beforeWrite?.(handle)
        return Reflect.apply(method, handle, args)
      },
    })
    restoreFileHandles = () => {
      handles.sync = realSync
      handles.write = realWrite
    }
  }
  const observer: FileHandleObserver = { sync, beforeWrite }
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

async function failSyncs(reason: string, fails: (stamp: Stats) => boolean) {
  let failures = 0
  const hooks = await observeFileHandles(async (handle, sync) => {
    if (!fails(fstatSync(handle.fd))) return await sync()
    failures += 1
    throw new Error(reason)
  })
  return { ...hooks, failures: () => failures }
}

interface HeldSync {
  readonly node: string
  readonly lockSize: number | undefined
  readonly fileSize: number | undefined
}

interface WriteObservation {
  readonly node: string
  readonly fileSize: number | undefined
  readonly synced: readonly HeldSync[]
}

async function holdSyncs(file: string) {
  const sizeOf = (path: string) => statSync(path, { throwIfNoEntry: false })?.size
  const gates: (() => void)[] = []
  const seen: HeldSync[] = []
  const synced: HeldSync[] = []
  const writes: WriteObservation[] = []
  const pending = new Set<Promise<void>>()
  const started = new Set<Promise<unknown>>()
  let holding = true
  let waiter = Promise.withResolvers<typeof SYNC_HELD>()
  const hooks = await observeFileHandles(
    (handle, sync) => {
      const work = (async () => {
        const held = {
          node: nodeOf(fstatSync(handle.fd)),
          lockSize: sizeOf(`${file}.lock`),
          fileSize: sizeOf(file),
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
    (handle) => {
      writes.push({
        node: nodeOf(fstatSync(handle.fd)),
        fileSize: sizeOf(file),
        synced: [...synced],
      })
    },
  )
  const firstOf = <T>(work: Promise<T>) => {
    started.add(work)
    return settledInRealTime(
      "a file sync or the record operation to finish",
      Promise.race([work, waiter.promise]),
    )
  }
  return {
    seen: seen as readonly HeldSync[],
    writes: writes as readonly WriteObservation[],
    answered: <T>(work: Promise<T>) =>
      work.then(() => ({ running: pending.size, synced: [...synced] as readonly HeldSync[] })),
    running: () => pending.size,
    synced: () => [...synced],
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
  atAnswer: Promise<{ readonly running: number; readonly synced: readonly HeldSync[] }>,
  lock: string,
) {
  const { running, synced } = await atAnswer
  expect(running).toBe(0)
  expect(synced.filter(({ node }) => node === lock).map(({ lockSize }) => lockSize)).toContain(
    MARKED,
  )
  return synced
}

function expectSyncsBeforeMark(
  writes: readonly WriteObservation[],
  {
    records,
    directory,
    lock,
  }: { readonly records: string; readonly directory: string; readonly lock: string },
) {
  expect(
    writes
      .filter(({ node }) => node === lock)
      .map(({ fileSize, synced }) => ({
        records:
          fileSize !== undefined &&
          fileSize > 0 &&
          synced.some((sync) => sync.node === records && sync.fileSize === fileSize),
        directory: synced.some(
          (sync) => sync.node === directory && sync.fileSize !== undefined && sync.lockSize === 0,
        ),
      })),
  ).toEqual([{ records: true, directory: true }])
}

test("the file handle seam sees only the syncs run inside its own scope", async () => {
  const syncs = await holdSyncs(join(temp(), "records.jsonl"))
  let unrelatedSyncs = 0
  const unrelated = await open(join(temp(), "unrelated"), "w")
  try {
    const unrelatedObserver = await observeFileHandles(async () => {
      unrelatedSyncs += 1
    })
    try {
      expect(await syncs.firstOf(unrelated.sync().then(() => "synced"))).toBe("synced")
      expect(unrelatedSyncs).toBe(0)
      expect(
        await syncs.firstOf(unrelatedObserver.run(() => unrelated.sync()).then(() => "synced")),
      ).toBe("synced")
      expect(unrelatedSyncs).toBe(1)
      expect(syncs.seen).toEqual([])
    } finally {
      unrelatedObserver.restore()
    }
  } finally {
    await unrelated.close()
    await syncs.restore()
  }
})

test("opening an empty store and taking its journal lock do not wait for syncs, and appends sync before confirmation", async () => {
  const file = join(temp(), "home", "records.jsonl")
  const atConfirmation: { readonly running: number; readonly covered: boolean }[] = []
  const syncs = await holdSyncs(file)
  const { target, confirmed } = keeperStore(file, async (prefix) => {
    const running = syncs.running()
    const done = syncs.synced()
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
    expect((await stat(`${file}.lock`)).size).toBe(0)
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
      const lock = nodeOf(await stat(`${file}.lock`))
      const synced = await expectMarkSyncedBeforeAnswer(atAnswer, lock)
      expect(
        synced.filter(({ node }) => node === records).map(({ fileSize }) => fileSize),
      ).toContain(size)
    }
    const records = nodeOf(await stat(file))
    const lock = nodeOf(await stat(`${file}.lock`))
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

test("opening a missing or blank-line store and taking its journal lock issue no lock or directory syncs", async () => {
  const file = join(temp(), "records.jsonl")
  const missing = join(temp(), "home", "records.jsonl")
  await writeFile(file, "\n")
  const source = JSON.stringify(join(import.meta.dir, "host-file-records.ts"))
  const child = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
      import { fstatSync, writeSync } from "node:fs";
      import { open } from "node:fs/promises";
      import { createHostFileRecords, withHostFileLock } from ${source};
      const { file, missing, binding, journal } = ${JSON.stringify({ file, missing, binding, journal })};
      const probe = await open(file, "r");
      const records = fstatSync(probe.fd);
      const handles = Object.getPrototypeOf(probe);
      await probe.close();
      const unexpected = [];
      let recordSyncs = 0;
      for (const method of ["sync", "datasync"]) {
        const perform = handles[method];
        handles[method] = function () {
          if (this.fd >= 0) {
            const stamp = fstatSync(this.fd);
            if (stamp.dev === records.dev && stamp.ino === records.ino) {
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
      process.once("exit", () => writeSync(1, JSON.stringify({ outcomes, unexpected, recordSyncs })));
      for (const path of [missing, file]) {
        const target = createHostFileRecords({
          file: path, binding, journal: async () => ({kind:"found",value:journal}),
          findRow: async () => ({kind:"absent"}), confirmRows: async () => ({kind:"absent"}),
        });
        outcomes.push(await target.read(binding));
        outcomes.push(await withHostFileLock(path + ".journal", async () => "taken"));
      }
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
    expect(errors).toBe("")
    expect(code).toBe(0)
    expect(JSON.parse(output)).toEqual({
      outcomes: [{ kind: "absent" }, "taken", { kind: "absent" }, "taken"],
      unexpected: [],
      recordSyncs: 1,
    })
  } finally {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL")
    await child.exited
  }
  for (const path of [missing, file]) {
    expect((await stat(`${path}.lock`)).size).toBe(0)
    expect((await stat(`${path}.journal.lock`)).size).toBe(0)
  }
  expect(await readFile(file, "utf8")).toBe("\n")
})

test("an append whose sync of its records fails is not committed, its keeper is not asked, and a new store does not read its bytes before they are synced", async () => {
  const file = join(temp(), "records.jsonl")
  const { target, confirmed } = keeperStore(file)
  expect((await target.append(binding, [record("first")])).kind).toBe("committed")
  const saved = await stat(file)
  const before = confirmed.length
  const hooks = await failSyncs(
    "injected append sync failure",
    (stamp) => nodeOf(stamp) === nodeOf(saved) && stamp.size !== saved.size,
  )
  try {
    const answer = await hooks.run(() => target.append(binding, [record("second")]))
    expect({ failures: hooks.failures(), answer, confirmed: confirmed.slice(before) }).toEqual({
      failures: 1,
      answer: { kind: "unavailable", reason: "injected append sync failure" },
      confirmed: [],
    })
  } finally {
    hooks.restore()
  }
  expect(await readFile(file, "utf8")).toContain(`${JSON.stringify(record("second"))}\n`)
  const reader = keeperStore(file)
  const reading = await failSyncs(
    "injected read sync failure",
    (stamp) => nodeOf(stamp) === nodeOf(saved),
  )
  try {
    const answer = await reading.run(() => reader.target.read(binding))
    expect({ failures: reading.failures(), answer, confirmed: reader.confirmed }).toEqual({
      failures: 1,
      answer: { kind: "unavailable", reason: "injected read sync failure" },
      confirmed: [],
    })
  } finally {
    reading.restore()
  }
})

test.each([
  ["metadata", (file: string) => file],
  ["directory", dirname],
  ["placeholder directory", dirname],
  ["mark", (file: string) => `${file}.lock`],
  ["append", (file: string) => file],
] as const)(
  "a first append whose sync of its %s fails returns unavailable and skips keeper confirmation",
  async (failing, pathOf) => {
    const file = join(temp(), "records.jsonl")
    const hasPlaceholder = failing === "placeholder directory"
    if (hasPlaceholder) {
      const staged = `${file}.restore`
      await writeFile(staged, "\n")
      await rename(staged, file)
    }
    const { target, confirmed } = keeperStore(file)
    const first = record("first")
    const reason = `injected ${failing} sync failure`
    const hooks = await failSyncs(reason, (stamp) => {
      const expected = statSync(pathOf(file), { throwIfNoEntry: false })
      if (expected === undefined || nodeOf(stamp) !== nodeOf(expected)) return false
      if (failing === "mark") return stamp.size !== 0
      if (stamp.isDirectory()) return true
      return (
        readFileSync(file, "utf8").includes(`${JSON.stringify(first)}\n`) === (failing === "append")
      )
    })
    try {
      const answer = await hooks.run(() => target.append(binding, [first]))
      expect({ failures: hooks.failures(), answer, confirmed }).toEqual({
        failures: 1,
        answer: { kind: "unavailable", reason },
        confirmed: [],
      })
      if (failing === "metadata" || failing === "directory" || hasPlaceholder) {
        expect((await stat(`${file}.lock`)).size).toBe(0)
      }
    } finally {
      hooks.restore()
    }
  },
)

test("a record file found without its lock, as a launcher restores it, is marked only after the syncs of its records and its directory end, and is found only once that mark is synced", async () => {
  const file = await restoredFile("one")
  const records = nodeOf(await stat(file))
  const directory = nodeOf(await stat(dirname(file)))
  const syncs = await holdSyncs(file)
  try {
    const reading = syncs.run(() => store(file).read(binding))
    const atAnswer = syncs.answered(reading)
    const answer = await syncs.releaseAll(reading)
    if (answer.kind !== "found") throw new Error(JSON.stringify(answer))
    expect(answer.value.relayPositions.get("one")).toBe(1)
    const lock = nodeOf(await stat(`${file}.lock`))
    expect(await readFile(`${file}.lock`, "utf8")).toBe("initialized\n")
    expectSyncsBeforeMark(syncs.writes, { records, directory, lock })
    await expectMarkSyncedBeforeAnswer(atAnswer, lock)
    expect(syncs.seen.filter(({ node, lockSize }) => node === lock && lockSize === 0)).toEqual([])
  } finally {
    await syncs.restore()
  }
})

test.each([
  ["records", (file: string) => file],
  ["directory", dirname],
  ["directory before an append", dirname],
  ["mark", (file: string) => `${file}.lock`],
] as const)(
  "a restored file whose sync of its %s fails is unavailable, and its keeper is not asked",
  async (failing, pathOf) => {
    const file = await restoredFile("one")
    const original = await readFile(file, "utf8")
    const { target, confirmed } = keeperStore(file)
    const reason = `injected ${failing} sync failure`
    const hooks = await failSyncs(
      reason,
      (stamp) =>
        nodeOf(stamp) === nodeOf(statSync(pathOf(file))) &&
        !(failing === "mark" && stamp.size === 0),
    )
    try {
      const answer = await hooks.run(() =>
        failing === "directory before an append"
          ? target.append(binding, [record("two")])
          : target.read(binding),
      )
      expect({ failures: hooks.failures(), answer, confirmed }).toEqual({
        failures: 1,
        answer: { kind: "unavailable", reason },
        confirmed: [],
      })
      if (failing !== "mark") expect((await stat(`${file}.lock`)).size).toBe(0)
    } finally {
      hooks.restore()
    }
    if (failing !== "mark") {
      const retried = await target.read(binding)
      if (retried.kind !== "found") throw new Error(JSON.stringify(retried))
      expect(retried.value.relayPositions.get("one")).toBe(1)
      expect(await readFile(file, "utf8")).toBe(original)
      expect(await readFile(`${file}.lock`, "utf8")).toBe("initialized\n")
    }
  },
)

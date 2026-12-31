import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { appendFile, readFile, rm, unlink, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import type { HostRecord, RecordView } from "@legion/envoy-client/host/records"
import { turn } from "@legion/test-fixtures/fake-clock"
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

test("two appenders and a killed owner retain committed records", async () => {
  const file = join(temp(), "records.jsonl")
  expect((await store(file).append(binding, [record("initial")])).kind).toBe("committed")
  const owner = Bun.spawn(
    [
      process.execPath,
      "-e",
      `
    import { dlopen, FFIType } from "bun:ffi";
    import { open } from "node:fs/promises";
    const file = await open(${JSON.stringify(file + ".lock")}, "r+");
    const libc = dlopen(process.platform === "darwin" ? "/usr/lib/libSystem.B.dylib" : "libc.so.6", {flock:{args:[FFIType.i32,FFIType.i32],returns:FFIType.i32}});
    if(libc.symbols.flock(file.fd, 2 | 4)!==0) process.exit(7);
    console.log("locked");
    await new Promise(() => {});
  `,
    ],
    { stdout: "pipe", stderr: "pipe" },
  )
  const reader = owner.stdout.getReader()
  try {
    expect(new TextDecoder().decode((await reader.read()).value)).toContain("locked")
    const children = ["a", "b"].map((prefix) =>
      Bun.spawn(
        [
          process.execPath,
          "-e",
          `
      import { createHostFileRecords } from ${JSON.stringify(join(import.meta.dir, "host-file-records.ts"))};
      const binding=${JSON.stringify(binding)};
      const target=createHostFileRecords({file:${JSON.stringify(file)},binding,journal:async()=>({kind:"found",value:${JSON.stringify(journal)}}),findRow:async()=>({kind:"absent"}),confirmRows:async()=>({kind:"absent"})});
      console.log("started");
      for(let i=0;i<8;i++){
        const answer=await target.append(binding,[{format:1,required:true,...binding,id:${JSON.stringify(prefix)}+i,recordedAt:1,kind:"relay-position",payload:{consumer:${JSON.stringify(prefix)}+i,sequence:1}}]);
        if(answer.kind!=="committed") throw new Error(JSON.stringify(answer));
      }
    `,
        ],
        { stdout: "pipe", stderr: "pipe" },
      ),
    )
    for (const child of children) {
      const started = child.stdout.getReader()
      expect(new TextDecoder().decode((await started.read()).value)).toContain("started")
      started.releaseLock()
    }
    owner.kill("SIGKILL")
    await owner.exited
    for (const child of children) {
      expect(await new Response(child.stderr).text()).toBe("")
      expect(await child.exited).toBe(0)
    }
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
    reader.releaseLock()
    owner.kill("SIGKILL")
    await owner.exited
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

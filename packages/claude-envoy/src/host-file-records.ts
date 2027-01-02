import { dlopen, FFIType, read as ffiRead } from "bun:ffi"
import { createHash, type Hash, randomBytes, randomUUID } from "node:crypto"
import { constants, type Stats } from "node:fs"
import { type FileHandle, mkdir, open, stat } from "node:fs/promises"
import { dirname, resolve } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import {
  type Binding,
  type ConfirmedHostRecords,
  createRecordProjection,
  type DurableEffect,
  type DurableReceipt,
  DurableReceiptSchema,
  type FoundRow,
  type HostRead,
  type HostRecord,
  type HostWrite,
  type JournalIdentity,
  type MayWrite,
  type PreparedRecordBatch,
  projectRecords,
  type RecordPrefixReference,
  type RecordProjection,
  type RecordView,
  type RefusedWrite,
  type RowReference,
  sameBinding,
  type Unavailable,
} from "@legion/envoy-client/host/records"

export interface HostFileRecordsOptions {
  readonly file: string
  readonly binding: Binding
  readonly journal: () => Promise<HostRead<JournalIdentity>>
  readonly findRow: (binding: Binding, identity: HandledIdentity, asOf: number) => Promise<FoundRow>
  readonly confirmRows: (
    binding: Binding,
    rows: readonly RowReference[],
  ) => Promise<HostRead<readonly DurableEffect[]>>
  readonly confirmRecords?: (prefix: RecordPrefixReference) => Promise<HostRead<DurableReceipt>>
  readonly steps?: HostFileSteps | undefined
}
export interface HostFileRecords extends ConfirmedHostRecords {
  confirmRows(
    binding: Binding,
    rows: readonly RowReference[],
  ): Promise<HostRead<readonly DurableEffect[]>>
  ensureMetadata(): Promise<HostRead<{ readonly secret: string }>>
  readRaw(): Promise<HostRead<string>>
  recoverLegacyRecords(records: readonly HostRecord[]): Promise<HostWrite>
  isNew(): boolean
}

const OPEN = constants.O_NONBLOCK | constants.O_NOFOLLOW
let calls: { flock(fd: number, operation: number): number; errno(): number } | undefined

function lockCalls(): NonNullable<typeof calls> {
  if (calls !== undefined) return calls
  const symbols = { flock: { args: [FFIType.i32, FFIType.i32], returns: FFIType.i32 } } as const
  const readErrno = (locate: () => Parameters<typeof ffiRead.i32>[0] | null): number => {
    const pointer = locate()
    if (pointer === null) throw new Error("Could not locate errno pointer")
    return ffiRead.i32(pointer)
  }
  if (process.platform === "linux") {
    const libc = dlopen("libc.so.6", {
      ...symbols,
      __errno_location: { args: [], returns: FFIType.ptr },
    })
    calls = {
      flock: libc.symbols.flock,
      errno: () => readErrno(() => libc.symbols.__errno_location()),
    }
  } else if (process.platform === "darwin") {
    const libc = dlopen("/usr/lib/libSystem.B.dylib", {
      ...symbols,
      __error: { args: [], returns: FFIType.ptr },
    })
    calls = { flock: libc.symbols.flock, errno: () => readErrno(() => libc.symbols.__error()) }
  } else throw new Error("Host record advisory locking requires Linux or macOS")
  return calls
}

async function syncDirectory(path: string): Promise<void> {
  const directory = await open(path, constants.O_RDONLY | OPEN)
  try {
    await directory.sync()
  } finally {
    await directory.close()
  }
}

async function writeAll(file: FileHandle, bytes: Buffer, position: number): Promise<void> {
  let offset = 0
  while (offset < bytes.length) {
    const result = await file.write(bytes, offset, bytes.length - offset, position + offset)
    if (result.bytesWritten === 0) throw new Error("Host record write made no progress")
    offset += result.bytesWritten
  }
}

async function clearMark(lock: FileHandle, error: unknown): Promise<void> {
  await lock.truncate(0).catch((cleanup: unknown) => {
    throw new Error(
      `${messageFor(error)}; the records mark was not cleared: ${messageFor(cleanup)}`,
      { cause: error },
    )
  })
}

export interface HostFileSteps {
  readonly check: () => void
  readonly run: <T>(step: () => Promise<T>) => Promise<T>
  readonly end: () => Promise<void>
}

export function hostFileSteps(): HostFileSteps {
  const running = new Set<Promise<unknown>>()
  let hasEnded = false
  const check = (): void => {
    if (hasEnded) throw new Error("the session's records have ended")
  }
  return {
    check,
    async run(step) {
      check()
      const work = step()
      running.add(work)
      try {
        return await work
      } finally {
        running.delete(work)
      }
    },
    async end() {
      hasEnded = true
      while (running.size > 0) await Promise.allSettled(running)
    },
  }
}

export function withHostFileLock<T>(
  path: string,
  operation: (lock: FileHandle) => Promise<T>,
  steps?: HostFileSteps,
  makeDirectory = true,
): Promise<T> {
  return steps === undefined
    ? lockedStep(path, operation, () => undefined, makeDirectory)
    : steps.run(() => lockedStep(path, operation, steps.check, makeDirectory))
}

async function lockedStep<T>(
  path: string,
  operation: (lock: FileHandle) => Promise<T>,
  check: () => void,
  makeDirectory: boolean,
): Promise<T> {
  if (makeDirectory) await mkdir(dirname(path), { recursive: true, mode: 0o700 })
  const lock = await open(`${path}.lock`, constants.O_RDWR | constants.O_CREAT | OPEN, 0o600)
  try {
    if (!(await lock.stat()).isFile()) throw new Error("Host record lock is not a regular file")
    const system = lockCalls()
    for (;;) {
      check()
      if (system.flock(lock.fd, 2 | 4) === 0) break
      const errno = system.errno()
      if (errno !== 4 && errno !== 11 && !(process.platform === "darwin" && errno === 35))
        throw new Error(`Host record advisory lock failed with errno ${errno}`)
      await delay(5)
    }
    check()
    return await operation(lock)
  } finally {
    await lock.close()
  }
}

interface FileState {
  readonly stamp: Stats
  readonly complete: number
  readonly projection: RecordProjection
  readonly hash: Hash
  readonly secret: string | undefined
  readonly anchor: Buffer
}
interface FileDraft extends FileState {
  readonly pending: readonly string[]
  readonly batch: PreparedRecordBatch
}

export function readHostFileRecords({
  binding,
  file: path,
  findRow,
}: Pick<HostFileRecordsOptions, "binding" | "file" | "findRow">): HostFileRecords {
  const unavailable = (error: unknown): Unavailable => ({
    kind: "unavailable",
    reason: messageFor(error),
  })
  const refuse = async (): Promise<Unavailable> =>
    unavailable(new Error("this session only reads the records of another session"))
  const wholeLines = async (): Promise<readonly string[]> => {
    const file = await open(path, constants.O_RDONLY | OPEN)
    try {
      const bytes = await file.readFile()
      const whole = bytes.subarray(0, bytes.lastIndexOf(10) + 1).toString("utf8")
      return (whole.match(/[^\n]*\n/g) ?? []).filter((raw) => raw !== "\n")
    } finally {
      await file.close()
    }
  }
  const search = async (
    address: Binding,
    identity: HandledIdentity,
    asOf: number,
  ): Promise<FoundRow> => {
    if (!sameBinding(binding, address) || identity.sessionId !== binding.sessionId)
      return unavailable(new Error("Row lookup belongs to another binding"))
    return await findRow(address, identity, asOf).catch(unavailable)
  }
  return {
    capability: "confirmed",
    async read(address) {
      if (!sameBinding(binding, address))
        return unavailable(new Error("Host records belong to another binding"))
      try {
        const lines = await wholeLines()
        return lines.length === 0
          ? unavailable(new Error("Host record file holds no whole record"))
          : projectRecords(binding, lines)
      } catch (error) {
        return unavailable(error)
      }
    },
    findRow: (address, identity) => search(address, identity, Infinity),
    findRepeat: search,
    readRaw: refuse,
    ensureMetadata: refuse,
    append: refuse,
    appendIf: refuse,
    recoverLegacyRecords: refuse,
    confirmRows: refuse,
    confirmRow: refuse,
    isNew: () => false,
  }
}

export function createHostFileRecords(options: HostFileRecordsOptions): HostFileRecords {
  const binding = { ...options.binding }
  const path = resolve(options.file)
  let cached: FileState | undefined
  let recordSeen = false
  let wasNew: boolean | undefined
  let confirmedPrefix: DurableReceipt | undefined
  let lane: Promise<unknown> = Promise.resolve()
  const storage = <T>(operation: () => Promise<T>): Promise<T> => {
    const result = lane.then(operation)
    lane = result.catch(() => undefined)
    return result
  }
  const unavailable = (error: unknown) => ({
    kind: "unavailable" as const,
    reason: messageFor(error),
  })
  const lost = (reason: string): Unavailable => ({ kind: "unavailable", reason, lost: true })
  const damaged = (reason: string): Unavailable => ({ kind: "unavailable", reason, damaged: true })
  const notSaved = (refused: { readonly kind: "absent" } | Unavailable) =>
    refused.kind === "absent" ? refused : unavailable(refused.reason)
  const locked = <T>(operation: (lock: FileHandle) => Promise<T>) =>
    withHostFileLock(path, operation, options.steps, !recordSeen)

  async function scan(lock: FileHandle, repair: boolean): Promise<HostRead<FileDraft>> {
    const initialized = (await lock.stat()).size !== 0
    let file: FileHandle
    try {
      file = await open(path, (repair ? constants.O_RDWR : constants.O_RDONLY) | OPEN)
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) throw error
      cached = undefined
      return initialized || recordSeen
        ? lost("Initialized host record file is missing")
        : { kind: "absent" }
    }
    try {
      const stamp = await file.stat()
      if (!stamp.isFile()) throw new Error("Host records are not a regular file")
      let previous = cached
      if (previous !== undefined) {
        const sameFile = previous.stamp.dev === stamp.dev && previous.stamp.ino === stamp.ino
        const unchanged =
          sameFile &&
          previous.stamp.size === stamp.size &&
          previous.stamp.mtimeMs === stamp.mtimeMs &&
          previous.stamp.ctimeMs === stamp.ctimeMs
        if (!unchanged) {
          if (!sameFile || stamp.size <= previous.stamp.size) previous = undefined
          else {
            const anchor = Buffer.allocUnsafe(previous.anchor.length)
            const result = await file.read(
              anchor,
              0,
              anchor.length,
              Math.max(0, previous.complete - anchor.length),
            )
            if (result.bytesRead !== anchor.length || !anchor.equals(previous.anchor))
              previous = undefined
          }
        }
      }
      const start = previous?.complete ?? 0
      const suffix = Buffer.allocUnsafe(stamp.size - start)
      let used = 0
      while (used < suffix.length) {
        const read = await file.read(suffix, used, suffix.length - used, start + used)
        if (read.bytesRead === 0) throw new Error("Host records ended during a read")
        used += read.bytesRead
      }
      const completeBytes = suffix.lastIndexOf(10) + 1
      const complete = start + completeBytes
      const bytes = suffix.subarray(0, completeBytes)
      const pending = (bytes.toString("utf8").match(/[^\n]*\n/g) ?? []).filter(
        (raw) => raw !== "\n",
      )
      const projection = previous?.projection ?? createRecordProjection(binding)
      const prepared = projection.prepare(pending)
      if (prepared.kind !== "found") return prepared
      let secret = previous?.secret
      for (const raw of pending) {
        if (!raw.includes("file-metadata")) continue
        const record = JSON.parse(raw) as { kind: string; payload?: { secret?: unknown } }
        if (record.kind !== "file-metadata") continue
        const value = record.payload?.secret
        if (secret !== undefined || typeof value !== "string" || !/^[0-9a-f]{64}$/.test(value))
          return damaged("Host record metadata is corrupt")
        secret = value
      }
      if (secret === undefined && pending.length !== 0)
        return damaged("Initialized host record metadata is missing")
      if (secret === undefined && (initialized || recordSeen))
        return lost("Initialized host record file holds no whole record")
      if (repair && complete !== stamp.size) await file.truncate(complete)
      if (completeBytes !== 0 || (repair && complete !== stamp.size)) await file.sync()
      if (!initialized && secret === undefined) return { kind: "absent" }
      if (!initialized && secret !== undefined) {
        await syncDirectory(dirname(path))
        try {
          await writeAll(lock, Buffer.from("initialized\n"), 0)
          await lock.sync()
        } catch (error) {
          await clearMark(lock, error)
          throw error
        }
      }
      const after = await file.stat()
      const named = await stat(path)
      if (named.dev !== after.dev || named.ino !== after.ino || named.size !== after.size)
        throw new Error("Host records changed during read")
      const hash = previous?.hash.copy() ?? createHash("sha256")
      hash.update(bytes)
      const anchor =
        completeBytes >= 4096
          ? Buffer.from(bytes.subarray(-4096))
          : Buffer.concat([previous?.anchor ?? Buffer.alloc(0), bytes]).subarray(-4096)
      recordSeen ||= secret !== undefined
      return {
        kind: "found",
        value: {
          stamp: after,
          complete,
          projection,
          hash,
          secret,
          anchor,
          pending,
          batch: prepared.value,
        },
      }
    } finally {
      await file.close()
    }
  }

  async function initialize(
    lock: FileHandle,
    imports?: readonly HostRecord[],
  ): Promise<HostRead<FileDraft>> {
    if (imports === undefined) {
      const current = await scan(lock, true)
      if (
        current.kind === "unavailable" ||
        (current.kind === "found" && current.value.secret !== undefined)
      )
        return current
    }
    const header =
      JSON.stringify({
        format: 1,
        required: false,
        ...binding,
        id: randomUUID(),
        recordedAt: Date.now(),
        kind: "file-metadata",
        payload: { secret: randomBytes(32).toString("hex") },
      }) + "\n"
    const lines = [header, ...(imports ?? []).map((record) => JSON.stringify(record) + "\n")]
    const prepared = createRecordProjection(binding).prepare(lines)
    if (prepared.kind !== "found") return notSaved(prepared)
    let file: FileHandle
    let created = false
    try {
      file = await open(path, constants.O_RDWR | constants.O_CREAT | constants.O_EXCL | OPEN, 0o600)
      created = true
    } catch (error) {
      if (!hasErrnoCode(error, "EEXIST")) throw error
      file = await open(path, constants.O_RDWR | OPEN)
    }
    try {
      let startOffset = 0
      if (!created) {
        const existing = await file.readFile()
        startOffset = existing.lastIndexOf(10) + 1
        if (!existing.subarray(0, startOffset).every((byte) => byte === 10)) {
          return unavailable(
            new Error(
              imports !== undefined
                ? "Host records reappeared during legacy recovery; read and retry"
                : "Host records changed during initialization",
            ),
          )
        }
        await file.truncate(startOffset)
      }
      await writeAll(file, Buffer.from(lines.join("")), startOffset)
      await file.sync()
    } finally {
      await file.close()
    }
    await syncDirectory(dirname(path))
    const unmarked = (await lock.stat()).size === 0
    try {
      await writeAll(lock, Buffer.from("initialized\n"), 0)
      await lock.sync()
    } catch (error) {
      if (unmarked) await clearMark(lock, error)
      throw error
    }
    cached = undefined
    return scan(lock, false)
  }

  async function confirmPrefix(current: FileState): Promise<HostRead<DurableReceipt>> {
    const journal = await options.journal()
    if (journal.kind !== "found")
      return journal.kind === "unavailable"
        ? journal
        : unavailable(new Error("Conversation journal is missing"))
    if (journal.value.journalId !== binding.journalId)
      return unavailable(new Error("Conversation journal binding changed"))
    const prefix: RecordPrefixReference = {
      binding,
      journal: journal.value,
      endByteExclusive: current.complete,
      digest: current.hash.copy().digest("hex"),
    }
    if (
      confirmedPrefix?.recordsThrough !== undefined &&
      confirmedPrefix.journal.incarnation === prefix.journal.incarnation &&
      confirmedPrefix.recordsThrough.endByteExclusive === prefix.endByteExclusive &&
      confirmedPrefix.recordsThrough.digest === prefix.digest
    )
      return { kind: "found", value: confirmedPrefix }
    if (options.confirmRecords === undefined)
      return {
        kind: "found",
        value: {
          binding,
          journal: journal.value,
          frontier: {
            kind: "bytes",
            fileId: path,
            startByte: 0,
            endByteExclusive: prefix.endByteExclusive,
            digest: prefix.digest,
          },
          fence: { kind: "local" },
          recordsThrough: prefix,
        },
      }
    const answer = await options.confirmRecords(prefix)
    if (answer.kind !== "found")
      return answer.kind === "unavailable"
        ? answer
        : unavailable(new Error("Keeper did not confirm host records"))
    const covered = answer.value.recordsThrough
    if (
      !DurableReceiptSchema.safeParse(answer.value).success ||
      !sameBinding(binding, answer.value.binding) ||
      covered === undefined ||
      !sameBinding(binding, covered.binding) ||
      covered.journal.journalId !== prefix.journal.journalId ||
      covered.journal.incarnation !== prefix.journal.incarnation ||
      covered.endByteExclusive !== prefix.endByteExclusive ||
      covered.digest !== prefix.digest ||
      answer.value.fence.kind !== "keeper"
    )
      return unavailable(new Error("Keeper confirmed a different host record prefix"))
    confirmedPrefix = answer.value
    return answer
  }

  async function publish(
    draft: FileDraft,
  ): Promise<HostRead<{ readonly view: RecordView; readonly receipt: DurableReceipt }>> {
    const confirmation = await confirmPrefix(draft)
    if (confirmation.kind !== "found") return confirmation
    const committed = draft.batch.commit()
    if (committed.kind !== "found") return committed
    cached = draft
    return { kind: "found", value: { view: committed.value, receipt: confirmation.value } }
  }

  async function readView(): Promise<HostRead<RecordView>> {
    return storage(async () => {
      const current = await locked((lock) => scan(lock, false))
      if (current.kind !== "found") return current
      const published = await publish(current.value)
      return published.kind === "found" ? { kind: "found", value: published.value.view } : published
    })
  }

  function viewOf({ projection, pending }: FileDraft): HostRead<RecordView> {
    const known = projection.read()
    return known.kind === "found"
      ? projectRecords(binding, [...known.value.records.map(({ raw }) => raw), ...pending])
      : known
  }

  function append(records: readonly HostRecord[], recover: boolean): Promise<HostWrite>
  function append(
    records: readonly HostRecord[],
    recover: boolean,
    may: MayWrite,
  ): Promise<HostWrite | RefusedWrite>
  async function append(
    records: readonly HostRecord[],
    recover: boolean,
    may?: MayWrite,
  ): Promise<HostWrite | RefusedWrite> {
    return await storage(async (): Promise<HostWrite | RefusedWrite> => {
      const written = await locked(async (lock): Promise<HostRead<FileDraft> | RefusedWrite> => {
        const current = await initialize(lock, recover ? records : undefined)
        if (current.kind !== "found" || recover) return current
        if (may !== undefined) {
          const view = viewOf(current.value)
          if (view.kind !== "found") return view
          if (!may(view.value)) return { kind: "refused" }
        }
        const pending = new Set(current.value.pending)
        const encoded = records
          .map((record) => JSON.stringify(record) + "\n")
          .filter((line) => !pending.has(line))
        const prepared = current.value.projection.prepare([...current.value.pending, ...encoded])
        if (prepared.kind !== "found") return notSaved(prepared)
        const suffix = Buffer.from(encoded.join(""))
        const file = await open(path, constants.O_RDWR | OPEN)
        let stamp: Stats
        try {
          const before = await file.stat()
          if (
            before.size !== current.value.complete ||
            before.ino !== current.value.stamp.ino ||
            before.dev !== current.value.stamp.dev
          )
            throw new Error("Host records changed outside their mutation lock")
          await writeAll(file, suffix, before.size)
          await file.sync()
          stamp = await stat(path)
          if (
            before.dev !== stamp.dev ||
            before.ino !== stamp.ino ||
            stamp.size !== before.size + suffix.length
          )
            throw new Error("Host records changed during append")
        } finally {
          await file.close()
        }
        return {
          kind: "found",
          value: {
            ...current.value,
            stamp,
            complete: stamp.size,
            hash: current.value.hash.copy().update(suffix),
            batch: prepared.value,
            anchor:
              suffix.length >= 4096
                ? Buffer.from(suffix.subarray(-4096))
                : Buffer.concat([current.value.anchor, suffix]).subarray(-4096),
          },
        }
      })
      if (written.kind !== "found")
        return written.kind === "absent"
          ? unavailable(new Error("Host record append wrote no prefix"))
          : written
      const published = await publish(written.value)
      return published.kind === "found"
        ? { kind: "committed", receipt: published.value.receipt }
        : published.kind === "unavailable"
          ? published
          : unavailable(new Error("Host records were not confirmed"))
    })
  }

  async function confirmRows(
    address: Binding,
    rows: readonly RowReference[],
  ): Promise<HostRead<readonly DurableEffect[]>> {
    if (!sameBinding(binding, address) || rows.some((row) => !sameBinding(binding, row.binding)))
      return unavailable(new Error("Row confirmation belongs to another binding"))
    if (rows.length === 0) return { kind: "found", value: [] }
    try {
      return await options.confirmRows(address, rows)
    } catch (error) {
      return unavailable(error)
    }
  }

  async function search(
    address: Binding,
    identity: HandledIdentity,
    asOf: number,
  ): Promise<FoundRow> {
    if (!sameBinding(binding, address) || identity.sessionId !== binding.sessionId)
      return unavailable(new Error("Row lookup belongs to another binding"))
    try {
      return await options.findRow(address, identity, asOf)
    } catch (error) {
      return unavailable(error)
    }
  }

  return {
    capability: "confirmed",
    async read(address) {
      if (!sameBinding(binding, address))
        return unavailable(new Error("Host records belong to another binding"))
      try {
        const current = await readView()
        if (current.kind === "found") wasNew ??= current.value.initialization === undefined
        else if (current.kind === "unavailable" && current.lost === true) wasNew ??= true
        return current
      } catch (error) {
        return unavailable(error)
      }
    },
    isNew: () => wasNew === true,
    async readRaw() {
      try {
        const current = await readView()
        return current.kind === "found"
          ? { kind: "found", value: current.value.records.map((record) => record.raw).join("") }
          : current
      } catch (error) {
        return unavailable(error)
      }
    },
    async ensureMetadata() {
      try {
        return await storage(async (): Promise<HostRead<{ readonly secret: string }>> => {
          const current = await locked((lock) => initialize(lock))
          if (current.kind !== "found") return current
          const published = await publish(current.value)
          if (published.kind !== "found") return published
          if (current.value.secret === undefined)
            return unavailable(new Error("Host record metadata is missing"))
          return { kind: "found", value: { secret: current.value.secret } }
        })
      } catch (error) {
        return unavailable(error)
      }
    },
    async append(address, records) {
      if (!sameBinding(binding, address))
        return unavailable(new Error("Host records belong to another binding"))
      try {
        return await append(records, false)
      } catch (error) {
        return unavailable(error)
      }
    },
    async appendIf(address, records, may) {
      if (!sameBinding(binding, address))
        return unavailable(new Error("Host records belong to another binding"))
      try {
        return await append(records, false, may)
      } catch (error) {
        return unavailable(error)
      }
    },
    async recoverLegacyRecords(records) {
      if (!records.some((record) => record.kind === "initialization"))
        return unavailable(new Error("Legacy recovery requires an initialization checkpoint"))
      try {
        return await append(records, true)
      } catch (error) {
        return unavailable(error)
      }
    },
    findRow: (address, identity) => search(address, identity, Infinity),
    findRepeat: search,
    confirmRows,
    async confirmRow(address, row) {
      const confirmed = await confirmRows(address, [row])
      if (confirmed.kind !== "found") return confirmed
      const [effect] = confirmed.value
      return effect === undefined
        ? unavailable(new Error("Row confirmation names no row"))
        : { kind: "found", value: effect }
    },
  }
}

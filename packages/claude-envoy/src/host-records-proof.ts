import { appendFile, readFile } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type {
  Binding,
  FoundRow,
  HostRecord,
  HostWrite,
  RowReference,
} from "@legion/envoy-client/host/records"
import type { HostFileRecords } from "./host-file-records"

export type HostRecordsProofOperation =
  | "read"
  | "findRow"
  | "confirmRow"
  | "append"
  | "hand-over"
  | "after-confirmRow"
  | "after-append"
  | "command-start"
  | "before-write"
  | "mod-before-next"
  | "mod-after-next"
  | "unknown-line"
  | "unknown-write"
  | "mod-moves"
export interface HostRecordsProofPoint {
  readonly binding?: Binding
  readonly uuid?: string
  readonly dispatchMessageId?: string | undefined
  readonly identity?: HandledIdentity | undefined
  readonly row?: RowReference | undefined
  readonly recordIds?: readonly string[]
}

export async function hostRecordsProof(
  operation: HostRecordsProofOperation,
  point: HostRecordsProofPoint,
): Promise<{ readonly kind: "unavailable"; readonly reason: string } | undefined> {
  const directory = process.env["LEGION_HOST_RECORDS_PROOF_DIR"]
  if (directory === undefined || directory === "") return undefined
  const identity = point.identity
  const row = point.row
  const event = {
    at: Date.now(),
    operation,
    pid: process.pid,
    ...(point.binding === undefined ? {} : { binding: point.binding }),
    ...(point.uuid === undefined ? {} : { uuid: point.uuid }),
    ...(point.dispatchMessageId === undefined
      ? {}
      : { dispatchMessageId: point.dispatchMessageId }),
    ...(identity === undefined
      ? {}
      : {
          identity: {
            sessionId: identity.sessionId,
            source: identity.source,
            ...(identity.sender === undefined ? {} : { sender: identity.sender }),
            ...(identity.wordsDigest === undefined
              ? {}
              : { wordsDigest: identity.wordsDigest }),
            ...(identity.eventId === undefined ? {} : { eventId: identity.eventId }),
            ...(identity.sourceEventId === undefined
              ? {}
              : { sourceEventId: identity.sourceEventId }),
            ...(identity.dedupeKey === undefined ? {} : { dedupeKey: identity.dedupeKey }),
            ...(identity.person === undefined
              ? {}
              : {
                  person: {
                    resource: identity.person.resource,
                    id: identity.person.id,
                    target: identity.person.target,
                    mode: identity.person.mode,
                    attempt: identity.person.attempt,
                  },
                }),
          },
        }),
    ...(row === undefined
      ? {}
      : {
          row: {
            binding: row.binding,
            journal: row.journal,
            location: row.location,
            ...(row.person === undefined
              ? {}
              : {
                  person: {
                    recipient: row.person.recipient,
                    uuid: row.person.uuid,
                    id: row.person.id,
                    attempt: row.person.attempt,
                    mode: row.person.mode,
                  },
                }),
          },
        }),
    ...(point.recordIds === undefined ? {} : { recordIds: point.recordIds }),
  }
  await appendFile(join(directory, "events.jsonl"), JSON.stringify(event) + "\n", { mode: 0o600 })
  for (;;) {
    let control: { operation?: unknown; action?: unknown; eventId?: unknown }
    try {
      control = JSON.parse(
        await readFile(join(directory, "control.json"), "utf8"),
      ) as typeof control
    } catch (error) {
      if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined
      if (error instanceof SyntaxError) {
        await delay(10)
        continue
      }
      throw error
    }
    if (
      ![control.operation].flat().includes(operation) ||
      (control.eventId !== undefined && control.eventId !== identity?.eventId)
    )
      return undefined
    if (control.action === "unavailable")
      return { kind: "unavailable", reason: `Proof control holds ${operation} unavailable` }
    if (control.action !== "hold") return undefined
    await delay(10)
  }
}

type Refused = Awaited<ReturnType<typeof hostRecordsProof>>

function identityIn(records: readonly HostRecord[]): HandledIdentity | undefined {
  for (const { payload } of records) if ("identity" in payload) return payload.identity
  return undefined
}

export function provenFileRecords(binding: Binding, store: HostFileRecords): HostFileRecords {
  const foundFor = new Map<string, HandledIdentity>()
  const step = async (
    operation: HostRecordsProofOperation,
    point: Omit<HostRecordsProofPoint, "binding">,
  ): Promise<Refused> => {
    try {
      return await hostRecordsProof(operation, { binding, ...point })
    } catch (error) {
      return { kind: "unavailable", reason: messageFor(error) }
    }
  }
  const append = async <Saved extends { readonly kind: string }>(
    records: readonly HostRecord[],
    save: () => Promise<Saved>,
  ): Promise<Saved | NonNullable<Refused>> => {
    const point = { recordIds: records.map(({ id }) => id), identity: identityIn(records) }
    const isStart = records.some(
      (record) => record.kind === "command-state" && record.payload.state === "started",
    )
    const refused =
      (await step("append", point)) ?? (isStart ? await step("command-start", point) : undefined)
    if (refused !== undefined) return refused
    const saved = await save()
    return saved.kind === "committed" ? ((await step("after-append", point)) ?? saved) : saved
  }
  const find = async (
    identity: HandledIdentity,
    search: () => Promise<FoundRow>,
  ): Promise<FoundRow> => {
    const refused = await step("findRow", { identity })
    if (refused !== undefined) return refused
    const found = await search()
    if (found.kind === "found" && process.env["LEGION_HOST_RECORDS_PROOF_DIR"]) {
      foundFor.set(JSON.stringify(found.value), identity)
    }
    return found
  }
  const confirmRows: HostFileRecords["confirmRows"] = async (address, rows) => {
    const points = rows.map((row) => ({ row, identity: foundFor.get(JSON.stringify(row)) }))
    for (const point of points) {
      const refused = await step("confirmRow", point)
      if (refused !== undefined) return refused
    }
    const confirmed = await store.confirmRows(address, rows)
    if (confirmed.kind !== "found") return confirmed
    for (const point of points) {
      const refused = await step("after-confirmRow", point)
      if (refused !== undefined) return refused
      foundFor.delete(JSON.stringify(point.row))
    }
    return confirmed
  }
  return {
    ...store,
    read: async (address) => (await step("read", {})) ?? (await store.read(address)),
    findRow: (address, identity) => find(identity, () => store.findRow(address, identity)),
    findRepeat: (address, identity, now) =>
      find(identity, () => store.findRepeat(address, identity, now)),
    append: (address, records) => append(records, () => store.append(address, records)),
    appendIf: (address, records, may) =>
      append(records, () => store.appendIf(address, records, may)),
    recoverLegacyRecords: (records) => append(records, () => store.recoverLegacyRecords(records)),
    confirmRows,
    async confirmRow(address, row) {
      const confirmed = await confirmRows(address, [row])
      if (confirmed.kind !== "found") return confirmed
      const [effect] = confirmed.value
      return effect === undefined
        ? { kind: "unavailable", reason: "Row confirmation names no row" }
        : { kind: "found", value: effect }
    },
  }
}


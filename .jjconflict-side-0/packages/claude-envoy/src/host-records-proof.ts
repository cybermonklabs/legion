import { appendFile, readFile } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { Binding, RowReference } from "@legion/envoy-client/host/records"

export type HostRecordsProofOperation =
  | "read"
  | "findRow"
  | "confirmRow"
  | "append"
  | "hand-over"
  | "after-confirmRow"
  | "after-append"
export interface HostRecordsProofPoint {
  readonly binding: Binding
  readonly identity?: HandledIdentity
  readonly row?: RowReference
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
    binding: point.binding,
    ...(identity === undefined
      ? {}
      : {
          identity: {
            sessionId: identity.sessionId,
            source: identity.source,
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
      control.operation !== operation ||
      (control.eventId !== undefined && control.eventId !== identity?.eventId)
    )
      return undefined
    if (control.action === "unavailable")
      return { kind: "unavailable", reason: `Proof control holds ${operation} unavailable` }
    if (control.action !== "hold") return undefined
    await delay(10)
  }
}

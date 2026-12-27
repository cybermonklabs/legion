import { join } from "node:path"
import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery"
import { type LedgerSnapshot, LedgerSnapshotSchema } from "@legion/envoy-client/delivery-ledger"
import { z } from "zod"
import { writeAtomicStateFile } from "./session-state"
import { readStateFile } from "./state-file"

export const ReplayStateFileSchema = LedgerSnapshotSchema.extend({
  consumer: ConsumerDeliverySnapshotSchema.optional(),
  host_records: z.boolean().optional(),
})

export type ReplayStateFile = z.infer<typeof ReplayStateFileSchema>

export function replayStateFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, `replay-${encodeURIComponent(sessionId)}.json`)
}

export async function readReplayState(file: string): Promise<ReplayStateFile> {
  return await readStateFile(file, ReplayStateFileSchema, { ledger: [] }, "holds no delivery state")
}

export async function writeReplayState(file: string, state: ReplayStateFile): Promise<void> {
  await writeAtomicStateFile(file, `${JSON.stringify(state)}\n`)
}

export interface ReplayStateWriter {
  ledger(snapshot: LedgerSnapshot): Promise<void>
  consumer(snapshot: ConsumerDeliverySnapshot): Promise<void>
  idle(): Promise<void>
}

export function replayStateWriter(file: string, restored: ReplayStateFile): ReplayStateWriter {
  let current: ReplayStateFile = restored
  let writing: Promise<void> = Promise.resolve()
  const write = (next: ReplayStateFile): Promise<void> => {
    current = next
    const run = writing.then(() => writeReplayState(file, current))
    writing = run.catch(() => undefined)
    return run
  }
  return {
    ledger: (snapshot) =>
      write(
        current.consumer === undefined ? snapshot : { ...snapshot, consumer: current.consumer },
      ),
    consumer: (snapshot) => write({ ...current, consumer: snapshot }),
    idle: () => writing,
  }
}

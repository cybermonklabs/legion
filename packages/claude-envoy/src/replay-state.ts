import { join } from "node:path"
import {
  ConsumerDeliverySnapshotSchema,
  LedgerSnapshotSchema,
} from "@legion/envoy-client/host/relay-records"
import type { z } from "zod"
import { readKeptFile } from "./kept-file"

export const ReplayStateFileSchema = LedgerSnapshotSchema.extend({
  consumer: ConsumerDeliverySnapshotSchema.optional(),
})

export type ReplayStateFile = z.infer<typeof ReplayStateFileSchema>

export function replayStateFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, `replay-${encodeURIComponent(sessionId)}.json`)
}

export async function readKeptReplayState(file: string): Promise<ReplayStateFile | undefined> {
  return await readKeptFile(file, (state) => ReplayStateFileSchema.parse(state))
}

import { join } from "node:path"
import { isDeepStrictEqual } from "node:util"
import {
  type ConsumerDeliverySnapshot,
  ConsumerDeliverySnapshotSchema,
} from "@legion/envoy-client/consumer-delivery"
import {
  type LedgerSnapshot,
  LedgerSnapshotSchema,
  type LedgerState,
} from "@legion/envoy-client/delivery-ledger"
import type { FollowWriter } from "@legion/envoy-client/host/removals"
import type { z } from "zod"
import { readKeptFile } from "./kept-file"
import { writeAtomicStateFile } from "./session-state"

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

export async function readReplayState(file: string): Promise<ReplayStateFile> {
  return (await readKeptReplayState(file)) ?? { ledger: [] }
}

export async function writeReplayState(file: string, state: ReplayStateFile): Promise<void> {
  await writeAtomicStateFile(file, `${JSON.stringify(state)}\n`)
}

export interface ReplayStateWriter {
  ledger(snapshot: LedgerSnapshot): Promise<LedgerState | undefined>
  readonly takeChanges?: FollowWriter["takeChanges"]
  readonly followAlways?: FollowWriter["followAlways"]
  readonly knownTopics?: () => readonly string[]
  consumer(snapshot: ConsumerDeliverySnapshot): Promise<void>
  idle(): Promise<void>
  state(): ReplayStateFile
  areFollowsSaved(): boolean
}

export function replayStateWriter(file: string, restored: ReplayStateFile): ReplayStateWriter {
  let current: ReplayStateFile = restored
  let saved: ReplayStateFile = restored
  let writing: Promise<void> = Promise.resolve()
  const write = (next: ReplayStateFile): Promise<void> => {
    current = next
    const run = writing.then(async () => {
      const newest = current
      await writeReplayState(file, newest)
      saved = newest
    })
    writing = run.catch(() => undefined)
    return run
  }
  return {
    async ledger(snapshot) {
      await write(
        current.consumer === undefined ? snapshot : { ...snapshot, consumer: current.consumer },
      )
      return undefined
    },
    consumer: (snapshot) => write({ ...current, consumer: snapshot }),
    async idle() {
      let landed: Promise<void> | undefined
      while (landed !== writing) {
        landed = writing
        await landed
      }
    },
    state: () => current,
    areFollowsSaved: () => isDeepStrictEqual(saved.state, current.state),
  }
}

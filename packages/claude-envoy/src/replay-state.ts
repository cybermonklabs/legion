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
import {
  PullRequestChecksEvidenceSchema,
  PullRequestCloseSchema,
  type PullRequestReopen,
} from "@legion/envoy-client/host/records-native"
import type { FollowWriter } from "@legion/envoy-client/host/removals"
import type { PullRequestChecksEvidence } from "@legion/envoy-client/pull-request-view"
import { z } from "zod"
import { readKeptFile } from "./kept-file"
import { writeAtomicStateFile } from "./session-state"

const savedClose = PullRequestCloseSchema.extend({
  id: z.string(),
  seenAt: z.number().optional(),
  ended: z.literal(true).optional(),
  restored: z.literal(true).optional(),
})

export type ReplayPullRequestClose = z.infer<typeof savedClose>

export const ReplayStateFileSchema = LedgerSnapshotSchema.extend({
  consumer: ConsumerDeliverySnapshotSchema.optional(),
  pullRequestCloses: z.array(savedClose).optional(),
  pullRequestChecks: z.array(PullRequestChecksEvidenceSchema).optional(),
  pullRequestReopens: z
    .array(
      z.object({
        key: z.string(),
        at: z.number(),
        eventId: z.string().optional(),
      }),
    )
    .optional(),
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
  readonly changePullRequestCloses?: (
    change: (pending: readonly ReplayPullRequestClose[]) => readonly ReplayPullRequestClose[],
  ) => Promise<void>
  readonly savePullRequestChecks?: (evidence: PullRequestChecksEvidence) => Promise<void>
  readonly savePullRequestReopened?: (reopen: PullRequestReopen) => Promise<void>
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
      await write({
        ...current,
        ...snapshot,
        state: snapshot.state,
      })
      return undefined
    },
    changePullRequestCloses: (change) => {
      const before = current.pullRequestCloses ?? []
      const next = change(before)
      return next === before && isDeepStrictEqual(saved.pullRequestCloses ?? [], next)
        ? writing
        : write({ ...current, pullRequestCloses: [...next] })
    },
    savePullRequestChecks(evidence) {
      const { key, eventId } = evidence
      const before = current.pullRequestChecks ?? []
      const kept = before.filter((one) =>
        key === undefined ? one.eventId !== eventId : one.key !== key,
      )
      return write({ ...current, pullRequestChecks: [...kept, evidence].slice(-1024) })
    },
    savePullRequestReopened(reopen) {
      const before = current.pullRequestReopens ?? []
      if (before.some(({ key, at }) => key === reopen.key && at > reopen.at)) return writing
      const kept = before.filter(({ key }) => key !== reopen.key)
      return write({ ...current, pullRequestReopens: [...kept, reopen].slice(-1024) })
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

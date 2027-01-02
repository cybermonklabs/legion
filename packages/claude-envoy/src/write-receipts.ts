import { join } from "node:path"
import { shellCommandFrom } from "@legion/contracts/agent-stream"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { Binding, ConfirmedHostRecords } from "@legion/envoy-client/host/records"
import {
  createWriteReceipts,
  promiseFileStore,
  promiseOf,
  type WriteReceipts,
  writtenInRecords,
} from "@legion/pi-shared/write-receipts"

const TURNS_DIRECTORY = "turns"

export const WRITE_RECEIPTS_SETTLE_MS = 5_000

export interface RecordedSession {
  readonly records: ConfirmedHostRecords
  readonly binding: Binding
}

export interface HostWriteReceipts {
  readonly ledger: WriteReceipts
  promises(body: string | undefined): WriteReceipts | undefined
  open(session: RecordedSession): Promise<void>
  completed(session: RecordedSession, identity: HandledIdentity): void
  inTranscript(
    sessionId: string,
    postIds: readonly string[] | undefined,
    holds: (postId: string) => Promise<boolean>,
  ): Promise<void>
  settle(timeoutMs: number): Promise<void>
}

export function hostWriteReceipts(options: {
  readonly stateDirectory: string
  readonly serving: () => string | undefined
  readonly dispatch: (timeoutMs: number) => Promise<DispatchClient | undefined>
  readonly warn: (text: string) => void
}): HostWriteReceipts {
  const { warn } = options
  const ledger = createWriteReceipts({
    store: promiseFileStore(join(options.stateDirectory, TURNS_DIRECTORY), warn),
    serving: options.serving,
    dispatch: options.dispatch,
    warn,
  })
  const unread = (error: unknown): void =>
    warn(
      `could not read whether this session's record holds a direct post owed a write receipt; it is read again at the next completion or start — ${messageFor(error)}`,
    )

  let reading = Promise.resolve()
  const inRecords = ({ records, binding }: RecordedSession): Promise<void> => {
    reading = reading
      .then(async () => {
        const owed = ledger.owed(binding.sessionId)
        if (owed.length === 0) return
        for (const promise of await writtenInRecords(records, binding, owed))
          ledger.written(promise)
      })
      .catch(unread)
    return reading
  }

  return {
    ledger,
    promises: (body) =>
      body === undefined || body.startsWith("/") || shellCommandFrom(body) !== undefined
        ? undefined
        : ledger,
    async open(session) {
      await ledger.serve(session.binding.sessionId)
      await inRecords(session)
    },
    completed(session, identity) {
      if (promiseOf(identity) !== undefined) void inRecords(session)
    },
    async inTranscript(sessionId, postIds, holds) {
      const lowest = new Map<string, (typeof owed)[number]>()
      const owed = ledger.owed(sessionId)
      for (const promise of owed) {
        if (postIds !== undefined && !postIds.includes(promise.commentId)) continue
        if (!lowest.has(promise.commentId)) lowest.set(promise.commentId, promise)
      }
      for (const [postId, promise] of lowest) {
        try {
          if (await holds(postId)) ledger.written(promise)
        } catch (error) {
          unread(error)
        }
      }
    },
    settle: (timeoutMs) => ledger.settle(AbortSignal.timeout(timeoutMs)),
  }
}

import { readdir, readFile, rm } from "node:fs/promises"
import { join } from "node:path"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { USER_TURN_ACCEPT_TIMEOUT_MS } from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { z } from "zod"
import { rememberBounded } from "./bounded-set"
import { writeAtomicStateFile } from "./session-state"

export interface PromisedReceipt {
  readonly sessionId: string
  readonly commentId: string
  readonly attempt: number
}

export type ReceiptDispatch = (timeoutMs: number) => Promise<DispatchClient | undefined>

export interface WriteReceipts {
  serve(sessionId: () => string, dispatch: ReceiptDispatch): Promise<void>
  promise(promised: PromisedReceipt): Promise<void>
  awaiting(): readonly string[]
  written(commentId: string): void
  retry(): void
  idle(): Promise<void>
}

const RECEIPT_TIMEOUT_MS = USER_TURN_ACCEPT_TIMEOUT_MS.comment

const WRITTEN_POSTS_MAX = 1_000

const RETRY_FIRST_MS = 1_000

const RETRY_LAST_MS = 60_000

const FINAL_REFUSALS: Readonly<Record<string, true>> = {
  ACCEPT_FORBIDDEN: true,
  COMMENT_NOT_FOUND: true,
  DELIVERY_NOT_FOUND: true,
  WRITE_RECEIPT_UNACCEPTED: true,
}

const RECORD_SUFFIX = ".json"

export const PROMISED_SUFFIX = ".promised"

const PromisedRecordSchema = z.object({
  comment_id: z.string().min(1),
  attempt: z.number().int().positive(),
})

interface OpenReceipt {
  readonly promised: PromisedReceipt
  seen: boolean
}

function promisedReceiptsDirectory(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, "turns", `${encodeURIComponent(sessionId)}${PROMISED_SUFFIX}`)
}

function recordFile(stateDirectory: string, promised: PromisedReceipt): string {
  const name = encodeURIComponent(handledAttemptKey(promised.commentId, promised.attempt))
  return join(
    promisedReceiptsDirectory(stateDirectory, promised.sessionId),
    `${name}${RECORD_SUFFIX}`,
  )
}

function refusedForGood(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError &&
    error.fromDispatch &&
    Object.hasOwn(FINAL_REFUSALS, error.code)
  )
}

export function writeReceipts(stateDirectory: string, warn: (text: string) => void): WriteReceipts {
  const open = new Map<string, OpenReceipt>()
  const rows = new Set<string>()
  const sending = new Set<string>()
  const pending = new Set<Promise<void>>()
  let serving: { readonly sessionId: () => string; readonly dispatch: ReceiptDispatch } | undefined
  let retryMs = RETRY_FIRST_MS
  let later: ReturnType<typeof setTimeout> | undefined

  const track = (work: Promise<void>): Promise<void> => {
    pending.add(work)
    const settle = (): void => {
      pending.delete(work)
    }
    work.then(settle, settle)
    return work
  }

  const keep = (promised: PromisedReceipt): void => {
    const key = JSON.stringify([promised.sessionId, promised.commentId, promised.attempt])
    if (!open.has(key)) open.set(key, { promised, seen: rows.has(promised.commentId) })
  }

  const retryLater = (): void => {
    if (later !== undefined) return
    later = setTimeout(() => {
      later = undefined
      retry()
    }, retryMs)
    later.unref()
    retryMs = Math.min(retryMs * 2, RETRY_LAST_MS)
  }

  const send = async (
    key: string,
    promised: PromisedReceipt,
    client: ReceiptDispatch,
  ): Promise<void> => {
    const { sessionId, commentId, attempt } = promised
    try {
      const dispatcher = await client(RECEIPT_TIMEOUT_MS)
      if (dispatcher === undefined) throw new Error("this session has no Dispatch credential")
      await dispatcher.recordCommentWritten(commentId, attempt, {
        actor: { id: sessionId, kind: "session" },
      })
      retryMs = RETRY_FIRST_MS
    } catch (error) {
      if (!refusedForGood(error)) {
        warn(
          `could not send the write receipt of the direct post ${commentId}, attempt ${attempt}; it is kept and sent again — ${messageFor(error)}`,
        )
        retryLater()
        return
      }
      warn(
        `Dispatch refused the write receipt of the direct post ${commentId}, attempt ${attempt}, so it is not sent again — ${messageFor(error)}`,
      )
    }
    open.delete(key)
    await rm(recordFile(stateDirectory, promised), { force: true }).catch((error: unknown) => {
      warn(
        `could not drop the kept write receipt of the direct post ${commentId}, which a restart sends again — ${messageFor(error)}`,
      )
    })
  }

  const retry = (commentId?: string): void => {
    if (serving === undefined) return
    const sessionId = serving.sessionId()
    for (const [key, { promised, seen }] of open) {
      if (!seen || promised.sessionId !== sessionId || sending.has(key)) continue
      if (commentId !== undefined && promised.commentId !== commentId) continue
      sending.add(key)
      void track(
        send(key, promised, serving.dispatch).finally(() => {
          sending.delete(key)
        }),
      )
    }
  }

  const restore = async (sessionId: string): Promise<void> => {
    const directory = promisedReceiptsDirectory(stateDirectory, sessionId)
    let names: string[]
    try {
      names = await readdir(directory)
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) return
      throw error
    }
    for (const name of names) {
      if (!name.endsWith(RECORD_SUFFIX)) continue
      try {
        const kept = PromisedRecordSchema.parse(
          JSON.parse(await readFile(join(directory, name), "utf8")),
        )
        keep({ sessionId, commentId: kept.comment_id, attempt: kept.attempt })
      } catch (error) {
        warn(
          `could not read the kept write receipt ${join(directory, name)}, so it is not sent — ${messageFor(error)}`,
        )
      }
    }
  }

  return {
    serve(sessionId, dispatch) {
      serving = { sessionId, dispatch }
      return track(
        restore(sessionId()).then(
          () => retry(),
          (error: unknown) => {
            warn(`could not read this session's kept write receipts — ${messageFor(error)}`)
            retry()
          },
        ),
      )
    },
    async promise(promised) {
      await track(
        writeAtomicStateFile(
          recordFile(stateDirectory, promised),
          `${JSON.stringify({ comment_id: promised.commentId, attempt: promised.attempt })}\n`,
        ).catch((error: unknown) => {
          warn(
            `could not keep the write receipt of the direct post ${promised.commentId}, so a restart before its row is written sends none — ${messageFor(error)}`,
          )
        }),
      )
      keep(promised)
      retry(promised.commentId)
    },
    awaiting() {
      const posts = new Set<string>()
      for (const { promised, seen } of open.values()) {
        if (!seen) posts.add(promised.commentId)
      }
      return [...posts]
    },
    written(commentId) {
      rememberBounded(rows, commentId, WRITTEN_POSTS_MAX)
      for (const receipt of open.values()) {
        if (receipt.promised.commentId === commentId) receipt.seen = true
      }
      retry(commentId)
    },
    retry: () => retry(),
    async idle() {
      while (pending.size > 0) await Promise.allSettled(pending)
    },
  }
}

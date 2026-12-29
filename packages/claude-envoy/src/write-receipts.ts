import { readdir, readFile, rm } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { USER_TURN_ACCEPT_TIMEOUT_MS } from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { z } from "zod"
import { rememberBounded, trimBounded } from "./bounded-set"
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
  settle(signal?: AbortSignal): Promise<void>
}

const RECEIPT_TIMEOUT_MS = USER_TURN_ACCEPT_TIMEOUT_MS.comment

const WRITTEN_POSTS_MAX = 1_000

const REPLAYED_ROWS_MAX = 10_000

const SETTLE_PACE_MS = 20

const SETTLE_LAST_MS = 2_000

const RETRY_FIRST_MS = 1_000

const RETRY_LAST_MS = 60_000

const FINAL_REFUSALS: Readonly<Record<string, true>> = {
  ACCEPT_FORBIDDEN: true,
  COMMENT_NOT_FOUND: true,
  DELIVERY_NOT_FOUND: true,
  WRITE_RECEIPT_UNACCEPTED: true,
}

const RECORD_SUFFIX = ".json"

const ATTEMPT_MARK = "#"

export const PROMISED_SUFFIX = ".promised"

const PromisedRecordSchema = z.object({
  comment_id: z.string().min(1),
  attempt: z.number().int().positive(),
})

interface OpenReceipt {
  readonly promised: PromisedReceipt
  seen: boolean
  kept: boolean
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
  const heldRows = new Set<string>()
  const promisedIds = new Set<string>()
  const sending = new Set<string>()
  const saving = new Set<string>()
  const pending = new Set<Promise<void>>()
  let serving: { readonly sessionId: () => string; readonly dispatch: ReceiptDispatch } | undefined
  let retryMs = RETRY_FIRST_MS
  let later: ReturnType<typeof setTimeout> | undefined
  let restoredFor: string | undefined
  let running: { readonly sessionId: string; readonly done: Promise<void> } | undefined
  let learnt = false

  const track = (work: Promise<void>): Promise<void> => {
    pending.add(work)
    const settle = (): void => {
      pending.delete(work)
    }
    work.then(settle, settle)
    return work
  }

  const seenRow = (commentId: string): boolean => rows.has(commentId) || heldRows.has(commentId)

  const remember = (commentId: string): void => {
    if (promisedIds.has(commentId)) {
      heldRows.add(commentId)
      return
    }
    const sessionId = serving?.sessionId()
    const settled = learnt && sessionId !== undefined && sessionId === restoredFor
    rememberBounded(rows, commentId, settled ? WRITTEN_POSTS_MAX : REPLAYED_ROWS_MAX)
  }

  const keep = (promised: PromisedReceipt, kept: boolean): string => {
    const key = JSON.stringify([promised.sessionId, promised.commentId, promised.attempt])
    const held = open.get(key)
    if (held === undefined) {
      open.set(key, { promised, seen: seenRow(promised.commentId), kept })
    } else if (kept) held.kept = true
    return key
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

  const save = async (key: string): Promise<void> => {
    const held = open.get(key)
    if (held === undefined || held.kept) return
    const { promised } = held
    const file = recordFile(stateDirectory, promised)
    try {
      await writeAtomicStateFile(
        file,
        `${JSON.stringify({ comment_id: promised.commentId, attempt: promised.attempt })}\n`,
      )
    } catch (error) {
      warn(
        `could not keep the write receipt of the direct post ${promised.commentId}, attempt ${promised.attempt}, so a restart before it is kept again sends none — ${messageFor(error)}`,
      )
      retryLater()
      return
    }
    if (open.has(key)) {
      held.kept = true
      return
    }
    await rm(file, { force: true }).catch((error: unknown) => {
      warn(
        `could not drop the kept write receipt of the direct post ${promised.commentId}, which a restart sends again — ${messageFor(error)}`,
      )
    })
  }

  const saveOnce = (key: string): Promise<void> => {
    if (saving.has(key)) return Promise.resolve()
    saving.add(key)
    return track(
      save(key).finally(() => {
        saving.delete(key)
      }),
    )
  }

  const unsettled = (): boolean => {
    const sessionId = serving?.sessionId()
    for (const { promised, seen, kept } of open.values()) {
      if (!kept) return true
      if (seen && promised.sessionId === sessionId) return true
    }
    return false
  }

  const retry = (commentId?: string): void => {
    for (const [key, held] of open) {
      if (commentId !== undefined && held.promised.commentId !== commentId) continue
      if (!held.kept) void saveOnce(key)
    }
    if (serving === undefined) return
    const sessionId = serving.sessionId()
    for (const [key, held] of open) {
      const { promised, seen } = held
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
        keep({ sessionId, commentId: kept.comment_id, attempt: kept.attempt }, true)
      } catch (error) {
        warn(
          `could not read the kept write receipt ${join(directory, name)}, so it is not sent — ${messageFor(error)}`,
        )
      }
    }
  }

  const learnPromised = async (): Promise<void> => {
    const turns = join(stateDirectory, "turns")
    let entries: string[]
    try {
      entries = await readdir(turns)
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) return
      throw error
    }
    for (const entry of entries) {
      if (!entry.endsWith(PROMISED_SUFFIX)) continue
      const names = await readdir(join(turns, entry)).catch(() => [] as string[])
      for (const name of names) {
        if (!name.endsWith(RECORD_SUFFIX)) continue
        const attempt = decodeURIComponent(name.slice(0, -RECORD_SUFFIX.length))
        const mark = attempt.lastIndexOf(ATTEMPT_MARK)
        if (mark > 0) promisedIds.add(attempt.slice(0, mark))
      }
    }
  }

  const followServed = (): Promise<void> => {
    const sessionId = serving?.sessionId()
    if (sessionId === undefined || sessionId === restoredFor) return Promise.resolve()
    if (running?.sessionId === sessionId) return running.done
    const done = track(
      restore(sessionId)
        .catch((error: unknown) => {
          warn(`could not read this session's kept write receipts — ${messageFor(error)}`)
        })
        .finally(() => {
          if (running?.sessionId !== sessionId) return
          running = undefined
          restoredFor = sessionId
          trimBounded(rows, WRITTEN_POSTS_MAX)
          retry()
        }),
    )
    running = { sessionId, done }
    return done
  }

  void track(
    learnPromised()
      .catch((error: unknown) => {
        warn(`could not read the write receipts this host keeps — ${messageFor(error)}`)
      })
      .finally(() => {
        learnt = true
        for (const commentId of promisedIds) {
          if (!rows.delete(commentId)) continue
          heldRows.add(commentId)
        }
      }),
  )

  const idleOnce = async (): Promise<void> => {
    while (pending.size > 0) await Promise.allSettled(pending)
  }

  return {
    serve(sessionId, dispatch) {
      serving = { sessionId, dispatch }
      return followServed()
    },
    async promise(promised) {
      await saveOnce(keep(promised, false))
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
      remember(commentId)
      void followServed()
      for (const receipt of open.values()) {
        if (receipt.promised.commentId === commentId) receipt.seen = true
      }
      retry(commentId)
    },
    retry: () => retry(),
    idle: idleOnce,
    async settle(given) {
      const signal = given ?? AbortSignal.timeout(SETTLE_LAST_MS)
      const ended = Promise.withResolvers<void>()
      if (signal.aborted) ended.resolve()
      else signal.addEventListener("abort", () => ended.resolve(), { once: true })
      while (!signal.aborted) {
        retry()
        await Promise.race([idleOnce(), ended.promise])
        if (signal.aborted || !unsettled()) return
        await Promise.race([delay(SETTLE_PACE_MS), ended.promise])
      }
    },
  }
}

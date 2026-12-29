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
  readonly messageId: string
  readonly attempt: number
}

export type ReceiptDispatch = (timeoutMs: number) => Promise<DispatchClient | undefined>

export interface WriteReceipts {
  serve(sessionId: () => string, dispatch: ReceiptDispatch): Promise<void>
  promise(promised: PromisedReceipt): Promise<void>
  awaiting(): readonly string[]
  written(messageId: string): void
  retry(): void
  idle(): Promise<void>
}

const RECEIPT_TIMEOUT_MS = USER_TURN_ACCEPT_TIMEOUT_MS.message

const WRITTEN_MESSAGES_MAX = 1_000

const RETRY_FIRST_MS = 1_000

const RETRY_LAST_MS = 60_000

const FINAL_REFUSALS: ReadonlySet<string> = new Set([
  "WRITE_RECEIPT_UNACCEPTED",
  "ACCEPT_FORBIDDEN",
  "DELIVERY_NOT_FOUND",
  "MESSAGE_NOT_FOUND",
])

const RECORD_SUFFIX = ".json"

export const PROMISED_SUFFIX = ".promised"

const PromisedRecordSchema = z.object({
  message_id: z.string().min(1),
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
  const name = encodeURIComponent(handledAttemptKey(promised.messageId, promised.attempt))
  return join(
    promisedReceiptsDirectory(stateDirectory, promised.sessionId),
    `${name}${RECORD_SUFFIX}`,
  )
}

function refusedForGood(error: unknown): boolean {
  return (
    error instanceof DispatchServiceError && error.fromDispatch && FINAL_REFUSALS.has(error.code)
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
    const key = JSON.stringify([promised.sessionId, promised.messageId, promised.attempt])
    if (!open.has(key)) open.set(key, { promised, seen: rows.has(promised.messageId) })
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
    const { sessionId, messageId, attempt } = promised
    try {
      const dispatcher = await client(RECEIPT_TIMEOUT_MS)
      if (dispatcher === undefined) throw new Error("this session has no Dispatch credential")
      await dispatcher.recordMessageWritten(messageId, attempt, {
        actor: { id: sessionId, kind: "session" },
      })
      retryMs = RETRY_FIRST_MS
    } catch (error) {
      if (!refusedForGood(error)) {
        warn(
          `could not send the write receipt of Dispatch message ${messageId}, attempt ${attempt}; it is kept and sent again — ${messageFor(error)}`,
        )
        retryLater()
        return
      }
      warn(
        `Dispatch refused the write receipt of message ${messageId}, attempt ${attempt}, so it is not sent again — ${messageFor(error)}`,
      )
    }
    open.delete(key)
    await rm(recordFile(stateDirectory, promised), { force: true }).catch((error: unknown) => {
      warn(
        `could not drop the kept write receipt of Dispatch message ${messageId}, which a restart sends again — ${messageFor(error)}`,
      )
    })
  }

  const retry = (messageId?: string): void => {
    if (serving === undefined) return
    const sessionId = serving.sessionId()
    for (const [key, { promised, seen }] of open) {
      if (!seen || promised.sessionId !== sessionId || sending.has(key)) continue
      if (messageId !== undefined && promised.messageId !== messageId) continue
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
        keep({ sessionId, messageId: kept.message_id, attempt: kept.attempt })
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
          `${JSON.stringify({ message_id: promised.messageId, attempt: promised.attempt })}\n`,
        ).catch((error: unknown) => {
          warn(
            `could not keep the write receipt of Dispatch message ${promised.messageId}, so a restart before its row is written sends none — ${messageFor(error)}`,
          )
        }),
      )
      keep(promised)
      retry(promised.messageId)
    },
    awaiting() {
      const messages = new Set<string>()
      for (const { promised, seen } of open.values()) {
        if (!seen) messages.add(promised.messageId)
      }
      return [...messages]
    },
    written(messageId) {
      rememberBounded(rows, messageId, WRITTEN_MESSAGES_MAX)
      for (const receipt of open.values()) {
        if (receipt.promised.messageId === messageId) receipt.seen = true
      }
      retry(messageId)
    },
    retry: () => retry(),
    async idle() {
      while (pending.size > 0) await Promise.allSettled(pending)
    },
  }
}

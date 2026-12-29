import { randomUUID } from "node:crypto"
import { createConnection } from "node:net"
import { isDeepStrictEqual } from "node:util"
import type {
  DurableReceipt,
  RecordPrefixReference,
  RowReference,
  TakeoverCheckpoint,
} from "@legion/envoy-client/host/records"

export const CLAUDE_SAVE_SOCKET = "LEGION_CLAUDE_SAVE_SOCKET"

const EXCHANGE_TIMEOUT_MS = 30_000

export interface ClaudeUnfencedWrite {
  readonly id: string
  readonly previousByteLen: number
  readonly currentByteLen: number
}

export interface ClaudeKeeperCapability {
  readonly kind: "ready"
  readonly sessionId: string
  readonly generation: string
  readonly owner: string
  readonly incarnation: string
  readonly transcriptFile?: string
  readonly recordsFile: string
  readonly unfencedWrite?: ClaudeUnfencedWrite
}

export interface ClaudeKeeperFailure {
  readonly kind: "unavailable" | "stale-owner"
  readonly reason: string
}

export interface ClaudeKeeperSaved {
  readonly kind: "committed"
  readonly generation: string
  readonly owner: string
  readonly rows: readonly RowReference[]
  readonly receipts: readonly DurableReceipt[]
  readonly recordsThrough?: RecordPrefixReference
}

export interface ClaudeKeeper {
  capability(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure>
  save(request: {
    readonly rows: readonly RowReference[]
    readonly recordsThrough?: RecordPrefixReference
  }): Promise<ClaudeKeeperSaved | ClaudeKeeperFailure>
  acknowledgeTakeover(
    checkpoint: TakeoverCheckpoint,
  ): Promise<{ readonly kind: "committed" } | ClaudeKeeperFailure>
}

function namesAnotherOwner(answer: { readonly kind: string }): answer is ClaudeKeeperFailure {
  return answer.kind === "stale-owner"
}

/**
 * Tells once that another process has the session, and asks the keeper nothing after that:
 * the launcher never takes a replaced process back, so to ask again only delays its end.
 */
export function watchKeeperOwner(
  keeper: ClaudeKeeper,
  replaced: (reason: string) => void,
): ClaudeKeeper {
  let ended: ClaudeKeeperFailure | undefined
  const watched = async <Answer extends { readonly kind: string }>(
    ask: () => Promise<Answer | ClaudeKeeperFailure>,
  ): Promise<Answer | ClaudeKeeperFailure> => {
    if (ended !== undefined) return ended
    const answer = await ask()
    if (namesAnotherOwner(answer) && ended === undefined) {
      ended = answer
      replaced(answer.reason)
    }
    return answer
  }
  return {
    capability: () => watched(() => keeper.capability()),
    save: (request) => watched(() => keeper.save(request)),
    acknowledgeTakeover: (checkpoint) => watched(() => keeper.acknowledgeTakeover(checkpoint)),
  }
}

type Fields = Readonly<Record<string, unknown>>

type Answer = { readonly kind: "answered"; readonly reply: Fields } | ClaudeKeeperFailure

function unavailable(reason: string): ClaudeKeeperFailure {
  return { kind: "unavailable", reason }
}

function isFields(value: unknown): value is Fields {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}

function isText(value: unknown): value is string {
  return typeof value === "string" && value !== ""
}

function isLength(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0
}

function exchange(socketPath: string, request: Fields): Promise<string> {
  const { promise, resolve, reject } = Promise.withResolvers<string>()
  const socket = createConnection(socketPath)
  let received = ""
  socket.setEncoding("utf8")
  socket.setTimeout(EXCHANGE_TIMEOUT_MS, () => {
    socket.destroy(new Error("the keeper did not answer the save request in time"))
  })
  socket.once("connect", () => {
    socket.write(`${JSON.stringify(request)}\n`)
  })
  socket.on("data", (chunk: string) => {
    received += chunk
  })
  socket.once("error", reject)
  socket.once("close", () => {
    if (received.endsWith("\n")) resolve(received)
    else reject(new Error("the keeper closed the save request before its answer was whole"))
  })
  return promise
}

function readUnfencedWrite(value: unknown): ClaudeUnfencedWrite | undefined {
  if (!isFields(value)) return undefined
  const { id, previousByteLen, currentByteLen } = value
  if (!isText(id) || !isLength(previousByteLen) || !isLength(currentByteLen)) return undefined
  return { id, previousByteLen, currentByteLen }
}

function readCapability(
  sessionId: string,
  reply: Fields,
): ClaudeKeeperCapability | ClaudeKeeperFailure {
  const { generation, owner, incarnation, recordsFile, transcriptFile } = reply
  const unfencedWrite = readUnfencedWrite(reply["unfencedWrite"])
  if (
    reply["kind"] !== "ready" ||
    reply["sessionId"] !== sessionId ||
    !isText(generation) ||
    !isText(owner) ||
    !isText(incarnation) ||
    !isText(recordsFile) ||
    (transcriptFile !== undefined && !isText(transcriptFile)) ||
    (reply["unfencedWrite"] !== undefined && unfencedWrite === undefined)
  ) {
    return unavailable("the keeper's capability is not one this host can use")
  }
  return {
    kind: "ready",
    sessionId,
    generation,
    owner,
    incarnation,
    recordsFile,
    ...(transcriptFile === undefined ? {} : { transcriptFile }),
    ...(unfencedWrite === undefined ? {} : { unfencedWrite }),
  }
}

export function createClaudeKeeper({
  sessionId,
  socketPath = process.env[CLAUDE_SAVE_SOCKET],
}: {
  readonly sessionId: string
  readonly socketPath?: string
}): ClaudeKeeper {
  let keeper: ClaudeKeeperCapability | undefined

  async function ask(fields: Fields): Promise<Answer> {
    if (!isText(socketPath)) return unavailable("this worker's launcher offers no save socket")
    const requestId = randomUUID()
    try {
      const reply: unknown = JSON.parse(
        await exchange(socketPath, { requestId, sessionId, ...fields }),
      )
      if (!isFields(reply) || reply["requestId"] !== requestId) {
        return unavailable("the keeper answered another request")
      }
      if (reply["kind"] === "unavailable" || reply["kind"] === "stale-owner") {
        return { kind: reply["kind"], reason: String(reply["reason"]) }
      }
      return { kind: "answered", reply }
    } catch (error) {
      return unavailable(error instanceof Error ? error.message : String(error))
    }
  }

  async function capability(): Promise<ClaudeKeeperCapability | ClaudeKeeperFailure> {
    const answer = await ask({ operation: "capability" })
    if (answer.kind !== "answered") return answer
    const read = readCapability(sessionId, answer.reply)
    if (read.kind === "ready") keeper = read
    return read
  }

  return {
    capability,
    async save({ rows, recordsThrough }) {
      const current = keeper ?? (await capability())
      if (current.kind !== "ready") return current
      const { generation, owner } = current
      const records = recordsThrough === undefined ? {} : { recordsThrough }
      const receipts: DurableReceipt[] = []
      for (const { binding, journal, location } of rows) {
        if (location.kind !== "bytes") {
          return unavailable("the keeper saves transcript bytes, not a numbered entry")
        }
        const fence = { kind: "keeper", generation, owner } as const
        receipts.push({ binding, journal, frontier: location, fence, ...records })
      }
      const answer = await ask({ rows, ...records })
      if (answer.kind !== "answered") return answer
      const saved = { kind: "committed", generation, owner, rows, receipts, ...records } as const
      const { requestId: _, ...confirmed } = answer.reply
      if (
        !isDeepStrictEqual(
          { rows: [], receipts: [], ...confirmed },
          JSON.parse(JSON.stringify(saved)),
        )
      ) {
        return unavailable("the keeper did not confirm exactly the requested references")
      }
      return saved
    },
    async acknowledgeTakeover(checkpoint) {
      const answer = await ask({ operation: "acknowledge-takeover", checkpoint })
      if (answer.kind !== "answered") return answer
      if (answer.reply["kind"] !== "committed") {
        return unavailable("the keeper did not confirm the takeover checkpoint")
      }
      return { kind: "committed" }
    },
  }
}

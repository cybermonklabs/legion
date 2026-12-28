import type {
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendResult,
} from "claude-code"
import {
  HOST_STOPPED,
  MOD_PLUGIN_NAME,
  type ModCallArguments,
  type ModCallResults,
  type ModContentBlock,
  type ModEvent,
  type ModTurnReason,
  type ModUnreadMessage,
  type ModWithdrawal,
  unreadRowPrompt,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "./mod-protocol"

const PROMPT_ROW_MS = 2_000

const TURN_START_MS = 2_000

const CARD_RECORD_MAX = 256

const CARD_KEY_PREFIX = "message:"

export interface WriterHost {
  readonly append: (args: SessionAppendArgs) => Promise<SessionAppendResult>
  readonly submit: (args: PromptSubmitArgs) => Promise<PromptSubmitResult>
  readonly storeGet: (key: string) => Promise<unknown>
  readonly storeSet: (key: string, value: unknown) => Promise<void>
  readonly storeDelete: (key: string) => Promise<void>
  readonly storeKeys: () => Promise<string[]>
}

interface WatchedRow {
  turnId?: string
  readonly at: number
  readonly message: ModUnreadMessage
}

export interface RowStamp {
  readonly wrote: "message" | "pointer"
  readonly dispatchMessageId?: string
}

interface AwaitedRow {
  readonly text: string
  readonly stamp: RowStamp
}

export type RecordedWrite = Exclude<ModCallResults["session.message"], { readonly deny: string }>

function recordedWrite(value: unknown): RecordedWrite | undefined {
  if (typeof value !== "object" || value === null) return undefined
  if (!("as" in value)) return undefined
  const { as } = value
  if (as === "prompt") return { as }
  if (as !== "row") return undefined
  const uuid = "uuid" in value ? value.uuid : undefined
  return typeof uuid === "string" ? { uuid, as } : undefined
}

export interface MessageWriterOptions {
  readonly engine: () => WriterHost | undefined
  readonly send: (event: ModEvent) => void
  readonly sleep: (ms: number) => Promise<void>
  readonly sessionId: () => string | undefined
  /**
   * Checks whether a transcript row with the given UUID exists on disk.
   * writeOnce calls this to detect a stale cache entry whose row was never
   * durably written (kill between in-memory accept and JSONL flush).
   */
  readonly reconcileDurableRow?: (uuid: string) => Promise<boolean>
  /**
   * Searches the transcript for a durable row whose rendered content carries
   * the given Envoy event ID in its `id:` YAML field.  writeOnce calls this
   * when the store has no cached result (absent cache: eviction, store failure,
   * crash before remember) and when the cache says {as: "prompt"} (stale prompt
   * cache), to reconcile against the transcript and avoid both lost messages and
   * duplicate insertions.
   */
  readonly findDurableWrite?: (eventId: string) => Promise<RecordedWrite | undefined>
}

export interface MessageWriter {
  readonly writeMessage: (
    engine: WriterHost,
    args: ModCallArguments["session.message"],
  ) => Promise<ModCallResults["session.message"]>
  readonly writeOnce: (
    engine: WriterHost,
    eventId: string,
    args: ModCallArguments["session.message"],
  ) => Promise<ModCallResults["session.message"]>
  readonly turnStarted: (turnId: string) => void
  readonly turnEnded: (turnId: string, reason: ModTurnReason) => Promise<ModWithdrawal | undefined>
  readonly pointAtTurnEnd: (turnId: string) => void
  readonly stepRequested: () => void
  readonly claimRow: (content: readonly ModContentBlock[]) => RowStamp | undefined
  readonly turn: () => string | undefined
  readonly idle: () => boolean
  readonly unread: () => string[]
  readonly withdraw: (args: ModCallArguments["session.withdraw"]) => boolean
  readonly cancelWithdrawal: (token: string) => Promise<ModCallResults["session.withdraw-cancel"]>
  readonly notePending: () => Promise<void> | undefined
  readonly rememberPrompt: (engine: WriterHost, eventId: string) => Promise<void>
  readonly pointerPending: () => Promise<void> | undefined
}

export function createMessageWriter(options: MessageWriterOptions): MessageWriter {
  const { send, sleep } = options
  let turn: string | undefined
  let prompting = false
  let promptEpoch = 0
  const watched = new Map<string, WatchedRow>()
  const awaitedRows: AwaitedRow[] = []
  let withdrawal: ModCallArguments["session.withdraw"] | undefined
  let committed: { readonly token: string; readonly stop: Promise<ModWithdrawal> } | undefined
  let noting: PromiseWithResolvers<void> | undefined
  let pointing: Promise<void> | undefined
  const writing = new Map<string, Promise<void>>()

  const recordKey = (eventId: string): string =>
    `${CARD_KEY_PREFIX}${options.sessionId() ?? ""}:${eventId}`

  const remember = async (
    engine: WriterHost,
    eventId: string,
    write: RecordedWrite,
  ): Promise<void> => {
    try {
      await engine.storeSet(recordKey(eventId), write)
      const keys = (await engine.storeKeys()).filter((key) => key.startsWith(CARD_KEY_PREFIX))
      for (const old of keys.slice(0, keys.length - CARD_RECORD_MAX)) {
        await engine.storeDelete(old)
      }
    } catch {}
  }

  const awaitRow = (text: string, stamp: RowStamp): { readonly drop: () => void } => {
    const waiting: AwaitedRow = { text, stamp }
    awaitedRows.push(waiting)
    const drop = (): void => {
      const at = awaitedRows.indexOf(waiting)
      if (at !== -1) awaitedRows.splice(at, 1)
    }
    return { drop }
  }

  const claimRow = (content: readonly ModContentBlock[]): RowStamp | undefined => {
    const text = content
      .map((block) => (typeof block["text"] === "string" ? block["text"] : ""))
      .join("\n")
    const at = awaitedRows.findIndex((waiting) => text.includes(waiting.text))
    const waiting = awaitedRows[at]
    if (waiting === undefined) return undefined
    awaitedRows.splice(at, 1)
    return waiting.stamp
  }

  const unread = (): string[] => {
    const ids = new Set<string>()
    for (const row of watched.values()) {
      if (row.message.kind === "person") ids.add(row.message.messageId)
    }
    return [...ids]
  }

  const pointAtUnread = (leaves: (uuid: string, row: WatchedRow) => boolean): void => {
    const unread: [string, WatchedRow][] = []
    for (const entry of watched) {
      const [uuid, row] = entry
      if (!leaves(uuid, row)) continue
      delete row.turnId
      unread.push(entry)
    }
    if (unread.length > 0) pointAt(unread)
  }

  const stopPrompting = (point = true): void => {
    prompting = false
    promptEpoch += 1
    if (point) pointAtUnread((_, row) => row.turnId === undefined)
  }

  const guardTurnStart = (): void => {
    const epoch = promptEpoch
    void (async () => {
      await sleep(TURN_START_MS)
      if (promptEpoch === epoch && prompting) stopPrompting()
    })()
  }

  const submitPrompt = async (
    engine: WriterHost,
    text: string,
    asUser: boolean,
    stamp: RowStamp,
  ): Promise<{ readonly drop?: string }> => {
    prompting = true
    const row = awaitRow(text, stamp)
    let answer: PromptSubmitResult
    try {
      answer = await engine.submit({ text, ...(asUser ? { asUser: true as const } : {}) })
    } catch (error) {
      row.drop()
      stopPrompting(stamp.wrote !== "pointer")
      throw error
    }
    if (answer.drop !== undefined) {
      row.drop()
      stopPrompting(stamp.wrote !== "pointer")
      return { drop: answer.drop }
    }
    void sleep(PROMPT_ROW_MS).then(row.drop)
    guardTurnStart()
    return {}
  }

  const pointAt = (rows: readonly [string, WatchedRow][]): void => {
    const engine = options.engine()
    if (engine === undefined) return
    const run = async (): Promise<void> => {
      const { drop } = await submitPrompt(
        engine,
        unreadRowPrompt(rows.map(([, row]) => row.message)),
        false,
        { wrote: "pointer" },
      )
      if (drop === HOST_STOPPED) return
      for (const [uuid, row] of rows) {
        if (row.message.kind === "card") watched.delete(uuid)
      }
    }
    const pending = run().catch(() => undefined)
    pointing = pending
    void pending.then(() => {
      if (pointing === pending) pointing = undefined
    })
  }

  const appendRow = async (
    engine: WriterHost,
    content: ModCallArguments["session.message"]["content"],
    stamp: RowStamp,
  ): Promise<
    | { readonly as: "row"; readonly uuid: string; readonly deny?: undefined }
    | { readonly deny: string; readonly as: "row"; readonly uuid?: undefined }
  > => {
    const answer = await engine.append({ message: { type: "user", content } })
    if (answer.deny !== undefined) return { deny: answer.deny, as: "row" }
    send({
      kind: "append",
      at: Date.now(),
      uuid: answer.uuid,
      door: "note",
      origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
      message: answer.message,
      ...stamp,
    })
    return { uuid: answer.uuid, as: "row" }
  }

  const writeMessage = async (
    engine: WriterHost,
    args: ModCallArguments["session.message"],
  ): Promise<ModCallResults["session.message"]> => {
    const note = noting
    if (note !== undefined) await note.promise
    const { message } = args
    if (message.kind === "status")
      return await appendRow(engine, args.content, { wrote: "message" })
    if (message.kind === "person" && pointing !== undefined) await pointing
    if (message.kind === "person" && unread().length >= WITHDRAWABLE_MESSAGE_LIMIT) {
      return {
        as: "prompt",
        deny: `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`,
      }
    }
    let stoppedCard = false
    const stamp: RowStamp =
      message.kind === "card" && message.dispatchMessageId !== undefined
        ? { wrote: "message", dispatchMessageId: message.dispatchMessageId }
        : { wrote: "message" }
    if (turn === undefined && !prompting) {
      const sent = await submitPrompt(engine, message.text, message.kind === "person", stamp)
      if (sent.drop === undefined) return { as: "prompt" }
      if (sent.drop !== HOST_STOPPED || message.kind === "person") {
        return { deny: sent.drop, as: "prompt" }
      }
      stoppedCard = true
    }
    const written = await appendRow(engine, args.content, stamp)
    if (written.deny !== undefined) return written
    watched.set(written.uuid, {
      message,
      at: Date.now(),
      ...(turn === undefined ? {} : { turnId: turn }),
    })
    if (turn === undefined && !prompting && !stoppedCard) {
      pointAtUnread((uuid) => uuid === written.uuid)
    }
    return written
  }

  const writeOnce = (
    engine: WriterHost,
    eventId: string,
    args: ModCallArguments["session.message"],
  ): Promise<ModCallResults["session.message"]> => {
    const settle = Promise.withResolvers<ModCallResults["session.message"]>()
    const behind = writing.get(eventId)
    const run = (behind === undefined ? Promise.resolve() : behind.catch(() => undefined)).then(
      async () => {
        let written: ModCallResults["session.message"]
        try {
          let recorded = recordedWrite(
            await engine.storeGet(recordKey(eventId)).catch(() => undefined),
          )
          if (
            recorded !== undefined &&
            recorded.as === "row" &&
            recorded.uuid !== undefined &&
            options.reconcileDurableRow !== undefined
          ) {
            const durable = await options.reconcileDurableRow(recorded.uuid)
            if (!durable) {
              await engine.storeDelete(recordKey(eventId)).catch(() => undefined)
              recorded = undefined
            }
          }
          if (
            recorded !== undefined &&
            recorded.as === "prompt" &&
            options.findDurableWrite !== undefined
          ) {
            const found = await options.findDurableWrite(eventId)
            if (found === undefined) {
              await engine.storeDelete(recordKey(eventId)).catch(() => undefined)
              recorded = undefined
            } else {
              recorded = found
            }
          }
          if (recorded === undefined && options.findDurableWrite !== undefined) {
            recorded = (await options.findDurableWrite(eventId)) ?? undefined
          }
          written = recorded ?? (await writeMessage(engine, args))
          if (recorded === undefined && written.deny === undefined) {
            await remember(engine, eventId, written)
          }
        } catch (error) {
          settle.reject(error)
          return
        }
        settle.resolve(written)
      },
    )
    writing.set(eventId, run)
    void run.finally(() => {
      if (writing.get(eventId) === run) writing.delete(eventId)
    })
    return settle.promise
  }

  const commitWithdrawal = async (
    armed: ModCallArguments["session.withdraw"],
    turnId: string,
    engine: WriterHost,
  ): Promise<ModWithdrawal> => {
    const rows: [string, WatchedRow][] = []
    const withdrawn = new Set<string>()
    for (const entry of watched) {
      const [, row] = entry
      if (row.turnId !== turnId || row.message.kind !== "person") continue
      rows.push(entry)
      withdrawn.add(row.message.messageId)
    }
    for (const id of armed.waiting) withdrawn.add(id)
    if (rows.length === 0) return { token: armed.token, withdrawn: [...withdrawn] }

    const note = Promise.withResolvers<void>()
    noting = note
    const them = rows.length === 1 ? "it" : "them"
    const quoted = rows.map(([, row]) => {
      const time = new Date(row.at).toISOString().slice(11, 19)
      const excerpt = row.message.text.trim().split(/\s+/u).slice(0, 12).join(" ")
      return `${time}Z ${JSON.stringify(excerpt)}`
    })
    try {
      const text = `The person withdrew ${rows.length} ${rows.length === 1 ? "message" : "messages"} before you acted on ${them}: ${quoted.join("; ")}. Do not act on ${them} unless the person sends ${them} again.`
      const answer = await engine.append({
        message: { type: "user", content: [{ type: "text", text }] },
      })
      if (answer.deny !== undefined)
        return { token: armed.token, withdrawn: [], error: answer.deny }
      for (const [uuid] of rows) watched.delete(uuid)
      return { token: armed.token, withdrawn: [...withdrawn] }
    } catch {
      return {
        token: armed.token,
        withdrawn: [],
        error: "Claude Code did not append the withdrawal note",
      }
    } finally {
      noting = undefined
      note.resolve()
    }
  }

  const turnEnded = async (
    turnId: string,
    reason: ModTurnReason,
  ): Promise<ModWithdrawal | undefined> => {
    if (turn === turnId) turn = undefined
    const armed = withdrawal?.turnId === turnId ? withdrawal : undefined
    if (armed !== undefined) withdrawal = undefined
    const engine = options.engine()
    if (
      armed === undefined ||
      reason !== "aborted" ||
      Date.now() >= armed.deadline ||
      engine === undefined
    ) {
      return undefined
    }
    const stop = commitWithdrawal(armed, turnId, engine)
    committed = { token: armed.token, stop }
    return await stop
  }

  return {
    writeMessage,
    writeOnce,
    turnStarted: (turnId: string): void => {
      turn = turnId
      prompting = false
      promptEpoch += 1
      for (const row of watched.values()) row.turnId ??= turnId
    },
    turnEnded,
    pointAtTurnEnd: (turnId) => pointAtUnread((_, row) => row.turnId === turnId),
    stepRequested: (): void => {
      for (const [uuid, row] of watched) {
        if (row.turnId === turn || row.turnId === undefined) watched.delete(uuid)
      }
    },
    claimRow,
    turn: () => turn,
    idle: () => turn === undefined && !prompting && noting === undefined,
    unread,
    withdraw(args) {
      if (turn !== args.turnId || Date.now() >= args.deadline) return false
      if (withdrawal !== undefined && Date.now() < withdrawal.deadline) return false
      withdrawal = args
      return true
    },
    async cancelWithdrawal(token) {
      if (withdrawal?.token === token) {
        withdrawal = undefined
        return { cancelled: true }
      }
      if (committed?.token === token) return { cancelled: false, stop: await committed.stop }
      return { cancelled: false }
    },
    notePending: () => noting?.promise,
    pointerPending: () => pointing,
    rememberPrompt: (engine, eventId) => remember(engine, eventId, { as: "prompt" }),
  }
}

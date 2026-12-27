import type {
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendResult,
} from "claude-code"
import {
  HOST_STOPPED,
  MOD_PLUGIN_NAME,
  type ModAppendDoor,
  type ModAppendOrigin,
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

const CARD_KEY_PREFIX = "message:"

// The server's host records decide what is handled, so this only answers a recent repeat.
const WRITTEN_MAX = 256

export interface WriterHost {
  readonly append: (args: SessionAppendArgs) => Promise<SessionAppendResult>
  readonly submit: (args: PromptSubmitArgs) => Promise<PromptSubmitResult>
  readonly storeGet: (key: string) => Promise<unknown>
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

export interface RowClaim {
  readonly stamp: RowStamp
  readonly attributionToken?: string
  readonly eventId?: string
}

interface AwaitedRow {
  readonly door: "prompt" | "note"
  readonly text: string
  readonly claim: RowClaim
}

function rowText(content: readonly ModContentBlock[]): string {
  return content
    .map((block) => (typeof block["text"] === "string" ? block["text"] : ""))
    .join("\n")
}

export interface MessageWriterOptions {
  readonly engine: () => WriterHost | undefined
  readonly send: (event: ModEvent) => void
  readonly sleep: (ms: number) => Promise<void>
  readonly sessionId: () => string | undefined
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
  readonly claimRow: (
    content: readonly ModContentBlock[],
    origin: ModAppendOrigin,
    door: ModAppendDoor,
  ) => RowClaim | undefined
  readonly turn: () => string | undefined
  readonly idle: () => boolean
  readonly unread: () => string[]
  readonly withdraw: (args: ModCallArguments["session.withdraw"]) => boolean
  readonly cancelWithdrawal: (token: string) => Promise<ModCallResults["session.withdraw-cancel"]>
  readonly notePending: () => Promise<void> | undefined
  readonly recordedRow: (engine: WriterHost, eventId: string) => Promise<string | undefined>
  readonly rememberPrompt: (eventId: string) => void
  /** Forgets the write of a row that never entered, so the event's next delivery writes it. */
  readonly rowRefused: (claim: RowClaim) => void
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
  const writing = new Map<string, Promise<ModCallResults["session.message"]>>()
  const written = new Map<string, ModCallResults["session.message"]>()
  // A prompt's row can be refused before its submit answers, when nothing is remembered yet.
  const refused = new Set<string>()
  let appending: Promise<void> = Promise.resolve()

  const rememberWritten = (key: string, result: ModCallResults["session.message"]): void => {
    written.set(key, result)
    const oldest = written.keys().next().value
    if (written.size > WRITTEN_MAX && oldest !== undefined) written.delete(oldest)
  }

  const recordKey = (eventId: string): string =>
    `${CARD_KEY_PREFIX}${options.sessionId() ?? ""}:${eventId}`

  const awaitRow = (
    door: AwaitedRow["door"],
    text: string,
    claim: RowClaim,
  ): { readonly drop: () => void } => {
    const waiting: AwaitedRow = { door, text, claim }
    awaitedRows.push(waiting)
    const drop = (): void => {
      const at = awaitedRows.indexOf(waiting)
      if (at !== -1) awaitedRows.splice(at, 1)
    }
    return { drop }
  }

  const claimRow: MessageWriter["claimRow"] = (content, origin, door) => {
    if (origin.kind !== "plugin" || origin.name !== MOD_PLUGIN_NAME) return undefined
    const text = rowText(content)
    const at = awaitedRows.findIndex(
      (waiting) => waiting.door === door && text.includes(waiting.text),
    )
    const waiting = awaitedRows[at]
    if (waiting === undefined) return undefined
    awaitedRows.splice(at, 1)
    return waiting.claim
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
    claim: RowClaim,
  ): Promise<{ readonly drop?: string }> => {
    prompting = true
    const row = awaitRow("prompt", text, claim)
    let answer: PromptSubmitResult
    try {
      answer = await engine.submit({ text, ...(asUser ? { asUser: true as const } : {}) })
    } catch (error) {
      row.drop()
      stopPrompting(claim.stamp.wrote !== "pointer")
      throw error
    }
    if (answer.drop !== undefined) {
      row.drop()
      stopPrompting(claim.stamp.wrote !== "pointer")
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
        { stamp: { wrote: "pointer" } },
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

  const appendNote = (
    engine: WriterHost,
    content: ModCallArguments["session.message"]["content"],
    claim?: RowClaim,
  ): Promise<SessionAppendResult> => {
    const run = appending.then(async () => {
      const row = claim === undefined ? undefined : awaitRow("note", rowText(content), claim)
      try {
        return await engine.append({ message: { type: "user", content } })
      } finally {
        row?.drop()
      }
    })
    appending = run.then(
      () => undefined,
      () => undefined,
    )
    return run
  }

  const writeMessage = async (
    engine: WriterHost,
    args: ModCallArguments["session.message"],
  ): Promise<ModCallResults["session.message"]> => {
    const note = noting
    if (note !== undefined) await note.promise
    if (args.message.kind === "person" && pointing !== undefined) await pointing
    if (args.message.kind === "person" && unread().length >= WITHDRAWABLE_MESSAGE_LIMIT) {
      return {
        as: "prompt",
        deny: `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`,
      }
    }
    let stoppedCard = false
    const { message } = args
    const stamp: RowStamp =
      message.kind === "card" && message.dispatchMessageId !== undefined
        ? { wrote: "message", dispatchMessageId: message.dispatchMessageId }
        : { wrote: "message" }
    const claim: RowClaim = {
      stamp,
      ...(args.attributionToken === undefined ? {} : { attributionToken: args.attributionToken }),
      ...(args.eventId === undefined ? {} : { eventId: args.eventId }),
    }
    if (turn === undefined && !prompting) {
      const sent = await submitPrompt(
        engine,
        args.message.text,
        args.message.kind === "person",
        claim,
      )
      if (sent.drop === undefined) return { as: "prompt" }
      if (sent.drop !== HOST_STOPPED || args.message.kind === "person") {
        return { deny: sent.drop, as: "prompt" }
      }
      stoppedCard = true
    }
    const answer = await appendNote(engine, args.content, claim)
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
    watched.set(answer.uuid, {
      message: args.message,
      at: Date.now(),
      ...(turn === undefined ? {} : { turnId: turn }),
    })
    if (turn === undefined && !prompting && !stoppedCard) {
      pointAtUnread((uuid) => uuid === answer.uuid)
    }
    return { uuid: answer.uuid, as: "row" }
  }

  const writeOnce = (
    engine: WriterHost,
    eventId: string,
    args: ModCallArguments["session.message"],
  ): Promise<ModCallResults["session.message"]> => {
    const key = recordKey(eventId)
    const behind = writing.get(key)
    const run = (async () => {
      await behind?.catch(() => undefined)
      const earlier = written.get(key)
      if (earlier !== undefined) return earlier
      refused.delete(key)
      const result = await writeMessage(engine, args)
      if (result.deny === undefined && !refused.delete(key)) rememberWritten(key, result)
      return result
    })()
    writing.set(key, run)
    const settle = (): void => {
      if (writing.get(key) === run) writing.delete(key)
    }
    void run.then(settle, settle)
    return run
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
      const answer = await appendNote(engine, [{ type: "text", text }])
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
    async recordedRow(engine, eventId) {
      const recorded: unknown = await engine.storeGet(recordKey(eventId))
      if (typeof recorded !== "object" || recorded === null) return undefined
      if (!("as" in recorded) || recorded.as !== "row" || !("uuid" in recorded)) return undefined
      return typeof recorded.uuid === "string" ? recorded.uuid : undefined
    },
    rememberPrompt: (eventId) => rememberWritten(recordKey(eventId), { as: "prompt" }),
    rowRefused({ eventId }) {
      if (eventId === undefined) return
      const key = recordKey(eventId)
      if (!written.delete(key)) refused.add(key)
    },
  }
}

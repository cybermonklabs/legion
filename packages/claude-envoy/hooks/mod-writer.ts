import type {
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendResult,
} from "claude-code"
import {
  type ComposerRecovery,
  HOST_STOPPED,
  MOD_NOTED_ROW_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallArguments,
  type ModCallResults,
  type ModContentBlock,
  type ModEvent,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  type ModStatusMessage,
  type ModTurnReason,
  type ModUnreadMessage,
  type ModWithdrawal,
  modVersionAtLeast,
  personRow,
  unreadRowPrompt,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "./mod-protocol"

const PROMPT_ROW_MS = 2_000
const UNANSWERED_ROW_MS = 10_000

const TURN_START_MS = 2_000
const WAKE_PAUSE_MS = 1_000
const WAKES_MAX = 4

const STOPPED_PROMPTS_MS = 500

const OPEN_CARDS_MAX = 8

const FOR_AN_ENDED_SESSION = { as: "prompt", waits: true } as const

const ENTERS_NEXT_TURN = "the next turn"

const CARD_RECORD_MAX = 256

const CARD_KEY_PREFIX = "message:"

type MessageResult = ModCallResults["session.message"]

const WITHDRAWN: MessageResult = {
  as: "row",
  deny: "the message was not written yet",
  withdrawn: true,
}

const UNSAVED: MessageResult = {
  as: "row",
  deny: "the record of this Dispatch message could not be saved",
}

const ENDED: MessageResult = { ...UNSAVED }

const ROW_REFUSED: MessageResult = { as: "row", deny: "Claude Code refused the message's row" }

const STATUS_OF_AN_ENDED_SESSION: MessageResult = {
  as: "row",
  deny: "the session that this line is for has ended",
}

export type RowPlace = "above" | "below" | "gone"

export interface WriterHost {
  readonly append: (args: SessionAppendArgs) => Promise<SessionAppendResult>
  readonly submit: (args: PromptSubmitArgs) => Promise<PromptSubmitResult>
  readonly rowStands: (uuid: string) => Promise<boolean | undefined>
  readonly placeOf: (uuid: string, answer: string) => Promise<RowPlace | undefined>
  readonly storeGet: (key: string) => Promise<unknown>
  readonly storeSet: (key: string, value: unknown) => Promise<void>
  readonly storeDelete: (key: string) => Promise<void>
  readonly storeKeys: () => Promise<string[]>
}

interface Arrival {
  readonly at: number
  readonly order: number
}

type MessageKind = ModCallArguments["session.message"]["message"]["kind"]

interface WriteName {
  readonly key: string
  readonly session?: string | undefined
  readonly isRecorded: boolean
  kind: MessageKind
  token?: string
}

interface NamedMessage {
  readonly message: ModUnreadMessage
  readonly name?: WriteName
  readonly arrival: Arrival
  readonly id?: string
  readonly isHeld?: boolean
}

interface EnteredPrompt {
  readonly name: WriteName
  readonly message: ModUnreadMessage
}

interface WatchedRow {
  turnId?: string
  awaitsAnswer?: boolean
  isBelowPrompt?: boolean
  isRequested?: boolean
  isCarried?: boolean
  isLeft?: boolean
  isStopped?: boolean
  isKept?: boolean
  readonly arrival: Arrival
  readonly content: readonly ModContentBlock[]
  readonly name?: WriteName
  readonly id?: string
  readonly uuid?: string
  readonly message: ModUnreadMessage | ModStatusMessage
  isHeld: boolean
  isOpen: boolean
  quote?: "sent" | "dropped" | "stands"
  wakes?: number
  isReported?: boolean
  isStored: boolean
  mayStand?: boolean
}

type PersonMessage = Extract<ModUnreadMessage, { readonly kind: "person" }>
type TurnRow = WatchedRow & { readonly message: ModUnreadMessage }

const startsTurn = (row: WatchedRow): row is TurnRow => row.message.kind !== "status"

interface TurnPrompt {
  readonly arrival: Arrival
  turnId?: string
  readonly name?: WriteName
  readonly message: PersonMessage
  answered: Promise<void>
  dropped: boolean
  keeping: boolean
  withdrawing: boolean
}

interface UnwrittenMessage {
  readonly name?: WriteName
  readonly personMessageId?: string
  readonly passed: PromiseWithResolvers<void>
  readonly withdrawn: PromiseWithResolvers<MessageResult>
  isWithdrawn: boolean
}

interface AttributedFrom {
  readonly goesAnew?: () => boolean
  readonly waiting?: UnwrittenMessage | undefined
}

export interface RowStamp {
  readonly wrote: "message" | "pointer"
  readonly dispatchMessageId?: string
  readonly isCard?: true
}

interface SentPrompt {
  readonly arrival: Arrival
  readonly content: readonly ModContentBlock[]
  readonly message: ModUnreadMessage
  readonly session: number
  readonly during?: string
}

interface StoredPrompt extends SentPrompt {
  turnId?: string
  awaitsAnswer?: boolean
  isRequested?: boolean
  isCarried?: boolean
  readonly name?: WriteName
}

type RowRefusal = "refused" | "unsaved"
type PromptRow = { readonly uuid: string } | RowRefusal | "unseen"

export interface RowClaim {
  readonly stamp: RowStamp
  readonly name?: WriteName
  readonly prompt?: SentPrompt
  readonly quoted?: readonly ModUnreadMessage[]
  readonly settle?: (row: PromptRow) => void
}

interface AwaitedRow extends RowClaim {
  readonly text: string
  readonly settle: (row: PromptRow) => void
  isForeign: boolean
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

function messageStamp(message: WatchedRow["message"]): RowStamp {
  if (message.kind === "status") return { wrote: "message" }
  const id = message.kind === "person" ? message.messageId : message.dispatchMessageId
  return {
    wrote: "message",
    ...(id === undefined ? {} : { dispatchMessageId: id }),
    ...(message.kind === "card" ? { isCard: true as const } : {}),
  }
}

export interface MessageWriterOptions {
  readonly claudeVersion: () => string | undefined
  readonly engine: () => WriterHost | undefined
  readonly send: (event: ModEvent) => void
  readonly sleep: (ms: number) => Promise<void>
  readonly sessionId: () => string | undefined
  readonly isSessionOver: (sessionId: string) => Promise<boolean>
  readonly attribute: (row: ModRowAttribution) => Promise<ModRowAttributionAnswer>
  readonly cardKept?: () => void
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
  readonly responded: (uuid: string) => void
  readonly modelAnswered: () => void
  readonly promptEnters: () => Promise<void>
  readonly stepBegins: () => () => void
  readonly sessionEnded: () => void
  readonly claimRow: (content: readonly ModContentBlock[]) => RowClaim | undefined
  readonly rowStored: (claim: RowClaim, uuid: string) => void
  readonly rowRefused: (claim: RowClaim, refusal: RowRefusal) => void
  readonly attributeLine: (
    claim: RowClaim,
    row: ModRowAttribution,
  ) => Promise<ModRowAttributionAnswer>
  readonly isNeeded: (claim: RowClaim) => boolean
  readonly appends: (content: readonly ModContentBlock[]) => boolean
  readonly claimForeignRow: (content: readonly ModContentBlock[]) => boolean
  readonly abortsTurn: () => void
  readonly turn: () => string | undefined
  readonly keepsCards: () => boolean
  readonly handOver: () => Promise<void>
  readonly isStopArmed: () => boolean
  readonly idle: () => boolean
  readonly unread: () => string[]
  readonly personAppend: () => Promise<void> | undefined
  readonly withdraw: (args: ModCallArguments["session.withdraw"]) => boolean
  readonly cancelWithdrawal: (token: string) => Promise<ModCallResults["session.withdraw-cancel"]>
  readonly takeBack: (
    args: ModCallArguments["session.take-back"],
  ) => ModCallResults["session.take-back"]["end"]
  readonly notePending: () => Promise<void> | undefined
  readonly recordedRow: (engine: WriterHost, eventId: string) => Promise<string | undefined>
  readonly composerStored: (
    prompt: Extract<ComposerRecovery, { kind: "prompt" }>,
    uuid: string,
  ) => void
  readonly pointerPending: () => Promise<void> | undefined
}

function contentText(content: readonly ModContentBlock[]): string {
  return content.map(({ text }) => (typeof text === "string" ? text : "")).join("\n")
}

export function createMessageWriter(options: MessageWriterOptions): MessageWriter {
  const { send, sleep } = options
  let turn: string | undefined
  let ending: string | undefined
  let aborted: string | undefined
  let prompting = false
  let promptEpoch = 0
  let turnsStarted = 0
  let sessionsEnded = 0
  let interrupted = false
  let abortsItself = false
  let answerRow: string | undefined
  let isAnswered = false
  let readStep: (() => void) | undefined
  let arrivals = 0
  const watched = new Map<string, WatchedRow>()
  const counted = new Map<string, WatchedRow>()
  const turnPrompts = new Set<TurnPrompt>()
  const awaitedRows: AwaitedRow[] = []
  let withdrawal: ModCallArguments["session.withdraw"] | undefined
  let committed: { readonly token: string; readonly stop: Promise<ModWithdrawal> } | undefined
  let noting: PromiseWithResolvers<void> | undefined
  let noteUnderWay: Promise<void> | undefined
  let pointing: Promise<void> | undefined
  const writing = new Map<string, Promise<MessageResult>>()
  const writtenEvents = new Set<string>()
  const written = new Map<string, { readonly write: RecordedWrite; readonly isLetGo: boolean }>()
  const openWrites = new Set<UnwrittenMessage>()
  const unwritten = new Set<UnwrittenMessage>()
  let appending: Promise<unknown> = Promise.resolve()
  let attributing: Promise<unknown> = Promise.resolve()
  let personAppending: Promise<void> | undefined
  const storedPrompts = new Map<string, StoredPrompt>()
  const enteredPrompts = new Map<string, EnteredPrompt>()
  const appendedRows = new Set<{ readonly text: string; readonly id: string | undefined }>()
  const unseenPrompts = new Set<string>()

  const arrived = (): Arrival => ({ at: Date.now(), order: ++arrivals })

  const claudeAtLeast = (minimum: string): boolean =>
    modVersionAtLeast(options.claudeVersion() ?? "", minimum)

  const recordKey = (eventId: string, session = options.sessionId()): string =>
    `${CARD_KEY_PREFIX}${session ?? ""}:${eventId}`

  const recordedName = (
    session: string | undefined,
    eventId: string,
    messageId: string | undefined,
    mark?: string,
  ): Pick<WriteName, "isRecorded" | "key"> => ({
    key: JSON.stringify([
      session,
      eventId,
      ...(messageId === undefined ? ["mark", mark] : ["message", messageId]),
    ]),
    isRecorded: true,
  })

  const nameOf = (
    eventId: string,
    {
      attributionToken,
      message,
      recordName,
      sessionId,
    }: Pick<
      ModCallArguments["session.message"],
      "attributionToken" | "message" | "recordName" | "sessionId"
    >,
  ): WriteName => {
    const session = sessionId ?? options.sessionId()
    const { kind } = message
    if (message.kind === "person" && attributionToken !== undefined) {
      return { ...recordedName(session, eventId, message.messageId), kind, token: attributionToken }
    }
    if (recordName === undefined) {
      return { key: eventId, kind, session: sessionId, isRecorded: false }
    }
    const id = message.kind === "card" ? message.dispatchMessageId : undefined
    return {
      ...recordedName(session, eventId, id, recordName),
      kind,
      ...(attributionToken === undefined ? {} : { token: attributionToken }),
    }
  }

  const remember = async (
    engine: WriterHost,
    { key, session, isRecorded }: WriteName,
    write: RecordedWrite,
    isLetGo = false,
  ): Promise<void> => {
    if (isRecorded) {
      written.set(key, { write, isLetGo })
      const oldest = written.keys().next().value
      if (written.size > CARD_RECORD_MAX && oldest !== undefined) written.delete(oldest)
      return
    }
    writtenEvents.add(key)
    try {
      await engine.storeSet(recordKey(key, session), write)
      const keys = (await engine.storeKeys()).filter((key) => key.startsWith(CARD_KEY_PREFIX))
      for (const old of keys.slice(0, keys.length - CARD_RECORD_MAX)) {
        await engine.storeDelete(old)
      }
    } catch {}
  }

  const overOrPassed = async (
    run: Promise<unknown>,
    write: Pick<UnwrittenMessage, "passed">,
  ): Promise<void> => {
    try {
      await Promise.race([run, write.passed.promise])
    } catch {}
  }

  const limited = (waiting: UnwrittenMessage | undefined) => {
    if (waiting !== undefined) return { passed: waiting.passed, starts: () => undefined }
    const passed = Promise.withResolvers<void>()
    return { passed, starts: () => void sleep(UNANSWERED_ROW_MS).then(passed.resolve) }
  }

  const goesBackUnseen = (name: WriteName | undefined): boolean => {
    if (name?.isRecorded !== true || unseenPrompts.has(name.key)) return false
    unseenPrompts.add(name.key)
    return true
  }

  const awaitRow = (
    text: string,
    claim: Omit<RowClaim, "settle">,
  ): {
    readonly drop: () => void
    readonly isAwaited: () => boolean
    readonly refusal: () => RowRefusal | undefined
    readonly settled: Promise<PromptRow>
  } => {
    const { promise, resolve } = Promise.withResolvers<PromptRow>()
    let refusal: RowRefusal | undefined
    const waiting: AwaitedRow = {
      ...claim,
      text,
      isForeign: false,
      settle: (row) => {
        if (row === "refused" || row === "unsaved") refusal = row
        resolve(row)
      },
    }
    awaitedRows.push(waiting)
    const drop = (): void => {
      const at = awaitedRows.indexOf(waiting)
      if (at === -1) return
      awaitedRows.splice(at, 1)
      resolve("unseen")
    }
    return {
      drop,
      isAwaited: () => awaitedRows.includes(waiting),
      refusal: () => refusal,
      settled: promise,
    }
  }

  const storePrompt = (uuid: string, prompt: SentPrompt, name: WriteName | undefined): void => {
    storedPrompts.set(uuid, {
      ...prompt,
      awaitsAnswer:
        turn !== undefined &&
        (prompt.during === turn || prompt.during === ENTERS_NEXT_TURN) &&
        !isAnswered,
      ...(turn === undefined ? {} : { turnId: turn }),
      ...(name === undefined ? {} : { name }),
    })
  }

  const claimAwaited = (
    content: readonly ModContentBlock[],
    isForeign: boolean,
  ): AwaitedRow | undefined => {
    const text = contentText(content)
    let found: AwaitedRow | undefined
    for (const waiting of awaitedRows) {
      if (!text.includes(waiting.text)) continue
      const longer = waiting.text.length - (found?.text.length ?? 0)
      const isOwnInTurn = turn !== undefined && found?.isForeign === true && !waiting.isForeign
      if (found === undefined || longer > 0 || (longer === 0 && isOwnInTurn)) found = waiting
    }
    if (found === undefined || found.isForeign !== isForeign) return undefined
    awaitedRows.splice(awaitedRows.indexOf(found), 1)
    return found
  }

  const settleRows = (rows: readonly WatchedRow[], how: "read" | "let go" = "read"): void => {
    const open = rows.filter(({ isOpen }) => isOpen)
    if (open.length === 0) return
    for (const row of open) row.isOpen = false
    const uuids = open.flatMap(({ id }) => id ?? [])
    send({ kind: how === "read" ? "rows-read" : "rows-let-go", uuids })
    const engine = options.engine()
    if (engine === undefined) return
    void (async () => {
      for (const { name, id, uuid } of open) {
        if (name === undefined || id === undefined) continue
        const write =
          uuid === undefined ? ({ as: "prompt" } as const) : { as: "row" as const, uuid }
        await remember(engine, name, write, how === "let go")
      }
    })()
  }

  const readRows = (read: readonly WatchedRow[]): void => {
    const rows = [...watched].filter(([, row]) => read.includes(row))
    for (const [uuid] of rows) watched.delete(uuid)
    settleRows(rows.map(([, row]) => row))
  }

  const countRows = (read: readonly WatchedRow[]): void => {
    for (const [uuid, row] of watched) if (read.includes(row)) counted.set(uuid, row)
    readRows(read)
  }

  const settlePrompts = (read: readonly [string, StoredPrompt][]): void => {
    if (read.length === 0) return
    for (const [uuid] of read) storedPrompts.delete(uuid)
    send({ kind: "rows-read", uuids: read.map(([uuid]) => uuid) })
    const engine = options.engine()
    if (engine === undefined) return
    for (const [, { name }] of read) {
      if (name !== undefined) void remember(engine, name, { as: "prompt" })
    }
  }

  const unread = (): string[] => {
    const ids = new Set<string>()
    for (const row of watched.values()) {
      if (row.isOpen && row.message.kind === "person") ids.add(row.message.messageId)
    }
    for (const prompt of turnPrompts) ids.add(prompt.message.messageId)
    for (const { message } of enteredPrompts.values()) {
      if (message.kind === "person") ids.add(message.messageId)
    }
    return [...ids]
  }

  const isInDoubt = (row: WatchedRow): boolean => row.isLeft === true && row.isCarried === true

  const hold = (row: WatchedRow): void => {
    row.isHeld = true
    row.isLeft = false
    if (row.quote === "sent" || row.quote === "stands") row.mayStand = true
    delete row.quote
  }

  const giveBack = (
    messages: readonly Pick<WatchedRow, "id" | "message" | "name">[],
    mayBeSeen = false,
  ): void => {
    if (messages.length === 0) return
    send({
      kind: "rows-given-back",
      uuids: messages.flatMap(({ message, id }) => (message.kind === "person" ? [] : (id ?? []))),
      messageIds: messages.flatMap(({ message }) =>
        message.kind === "person" ? message.messageId : [],
      ),
      tokens: messages.flatMap(({ name }) => name?.token ?? []),
      ...(mayBeSeen ? { mayBeSeen: true as const } : {}),
    })
  }

  const isIdleByItself = (): boolean => turn === undefined && !interrupted

  const giveBackHeld = (): void => {
    if (!isIdleByItself()) return
    const held = [...watched].filter(([, { isHeld, isOpen }]) => isHeld && isOpen)
    for (const [key] of held) watched.delete(key)
    const rows = held.map(([, row]) => row)
    giveBack(rows.filter(({ mayStand }) => mayStand !== true))
    giveBack(
      rows.filter(({ mayStand }) => mayStand === true),
      true,
    )
  }

  const isUnquoted = ({ quote, wakes = 0 }: WatchedRow, isAgain: boolean): boolean =>
    wakes < WAKES_MAX && (quote === undefined || (isAgain && quote === "dropped"))

  const pointAtUnread = (
    leaves: (uuid: string, row: WatchedRow) => boolean,
    isAgain = false,
  ): void => {
    ;(globalThis as unknown as { __trace?: (x: unknown) => void }).__trace?.(["point", [...watched].map(([k, r]) => [k.slice(0, 13), JSON.stringify(r.content).slice(-60), r.isHeld, r.isKept, r.turnId?.slice(0, 6), r.isStored, r.isRequested, r.isCarried, r.isLeft, r.quote, r.isOpen])])
    const unread: TurnRow[] = []
    const lines: WatchedRow[] = []
    const waiting: string[] = []
    for (const [uuid, row] of watched) {
      if (!leaves(uuid, row)) continue
      delete row.turnId
      if (row.isHeld || isInDoubt(row)) continue
      if (!startsTurn(row)) {
        if (row.isLeft === true) continue
        watched.delete(uuid)
        lines.push(row)
      } else if (isUnquoted(row, isAgain)) unread.push(row)
      else if (isAgain && row.quote !== "sent" && row.isReported !== true) {
        row.isReported = true
        waiting.push(row.id ?? uuid)
      }
    }
    settleRows(lines)
    if (waiting.length > 0) send({ kind: "rows-waiting", uuids: waiting })
    unread.sort((one, other) => one.arrival.order - other.arrival.order)
    if (unread.length > 0) pointAt(unread)
  }

  const wakeAgain = async (): Promise<void> => {
    if (![...watched.values()].some(({ quote }) => quote === "dropped")) return
    const epoch = promptEpoch
    await sleep(WAKE_PAUSE_MS)
    if (promptEpoch !== epoch || prompting || !isIdleByItself()) return
    pointAtUnread((_, row) => row.turnId === undefined, true)
  }

  const stopPrompting = (): void => {
    prompting = false
    promptEpoch += 1
    pointAtUnread((_, row) => row.turnId === undefined)
    void wakeAgain()
  }

  const rowsOf = (messages: readonly ModUnreadMessage[]): WatchedRow[] =>
    [...watched.values()].filter((row) => startsTurn(row) && messages.includes(row.message))

  const dropQuote = (quoted: readonly ModUnreadMessage[]): void => {
    for (const row of rowsOf(quoted)) if (row.quote === "sent") row.quote = "dropped"
  }

  const guardTurnStart = (quoted: readonly ModUnreadMessage[]): void => {
    const epoch = promptEpoch
    const turns = turnsStarted
    void (async () => {
      await sleep(TURN_START_MS)
      if (turnsStarted !== turns) return
      dropQuote(quoted)
      if (promptEpoch === epoch && prompting) stopPrompting()
      else void wakeAgain()
    })()
  }

  const submitPrompt = async (
    engine: WriterHost,
    text: string,
    asUser: boolean,
    claim: Omit<RowClaim, "settle">,
  ): Promise<{
    readonly drop?: string
    readonly isForeign: boolean
    readonly row: PromptRow | Promise<PromptRow>
  }> => {
    prompting = true
    const session = sessionsEnded
    const { quoted } = claim
    const row = awaitRow(text, claim)
    const startsNoTurn = (): void => {
      row.drop()
      dropQuote(quoted ?? [])
      stopPrompting()
    }
    let answer: PromptSubmitResult
    try {
      answer = await engine.submit({ text, ...(asUser ? { asUser: true as const } : {}) })
    } catch (error) {
      startsNoTurn()
      throw error
    }
    if (answer.drop !== undefined) {
      startsNoTurn()
      return {
        drop: answer.drop,
        isForeign: session !== sessionsEnded,
        row: row.refusal() ?? "unseen",
      }
    }
    if (quoted === undefined) void sleep(PROMPT_ROW_MS).then(row.drop)
    guardTurnStart(quoted ?? [])
    return { isForeign: session !== sessionsEnded, row: row.settled }
  }

  const pointAt = (rows: readonly TurnRow[]): void => {
    const engine = options.engine()
    if (engine === undefined) return
    for (const row of rows) {
      row.quote = "sent"
      row.wakes = (row.wakes ?? 0) + 1
    }
    const quoted = rows.map((row) => row.message)
    const sent = submitPrompt(engine, unreadRowPrompt(quoted), false, {
      stamp: { wrote: "pointer" },
      quoted,
    })
    const pending = sent.then(
      () => undefined,
      () => undefined,
    )
    pointing = pending
    void pending.then(() => {
      if (pointing === pending) pointing = undefined
    })
  }

  const report = (
    { message, uuid }: Extract<SessionAppendResult, { readonly uuid: string }>,
    stamp: RowStamp,
  ): void => {
    send({
      kind: "append",
      at: Date.now(),
      uuid,
      door: "note",
      origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
      message,
      ...stamp,
    })
  }

  const appendRow = <Answer>(
    engine: WriterHost,
    content: readonly ModContentBlock[],
    stored: (answer: SessionAppendResult, during: string | undefined) => Answer,
    isOver?: () => boolean,
    id?: string,
    waiting?: UnwrittenMessage,
  ): Promise<Answer | undefined> => {
    const limit = limited(waiting)
    const run = appending.then(async () => {
      if (isOver?.() === true) return undefined
      limit.starts()
      const answered = Promise.withResolvers<void>()
      const over = overOrPassed(answered.promise, limit)
      if (waiting !== undefined) unwritten.delete(waiting)
      if (waiting?.personMessageId !== undefined) personAppending = over
      const row = { text: contentText(content), id }
      appendedRows.add(row)
      const during = turn
      try {
        return stored(await engine.append({ message: { type: "user", content } }), during)
      } finally {
        appendedRows.delete(row)
        answered.resolve()
        if (personAppending === over) personAppending = undefined
      }
    })
    appending = overOrPassed(run, limit)
    return run
  }

  const writeAttributed = <Answer>(
    name: WriteName | undefined,
    isWithdrawn: () => boolean,
    write: (named?: (uuid: string) => Promise<unknown>) => Promise<Answer>,
    { goesAnew, waiting }: AttributedFrom = {},
  ): Promise<Answer | MessageResult> => {
    if (name?.token === undefined) return write()
    const limit = limited(waiting)
    const run = attributing.then(async (): Promise<Answer | MessageResult> => {
      for (;;) {
        const ahead = appending
        await ahead
        const { token } = name
        if (isWithdrawn() || token === undefined) return WITHDRAWN
        const note = { token, door: "note" } as const
        const { saved, ended } = await options.attribute({ ...note, phase: "before-write" })
        if (ended === true) return ENDED
        if (!saved && name.token === token) return UNSAVED
        if (!saved) {
          if (noting !== undefined) await noting.promise
          if (!isWithdrawn() && goesAnew?.() === true) return ENDED
        }
        if (!saved || ahead !== appending) continue
        limit.starts()
        return await write((uuid) => options.attribute({ ...note, phase: "after-write", uuid }))
      }
    })
    attributing = overOrPassed(run, limit)
    return run
  }

  const attributeLine: MessageWriter["attributeLine"] = async (claim, row) => {
    const answer = await options.attribute(row)
    const { name, prompt } = claim
    const token = name?.token
    const isOver = answer.saved || answer.ended === true || name?.kind !== prompt?.message.kind
    if (isOver || token === undefined || token === row.token) return answer
    return await attributeLine(claim, { ...row, token })
  }

  const goesAnew = (engine: WriterHost, row: NamedMessage): boolean => {
    const { arrival, id, isHeld, message, name } = row
    if (message.kind !== "person" || name?.kind !== "person" || id !== undefined) return false
    if (entersTurn()) enterTurn(engine, message, name)
    else if (isIdleByItself()) giveBack([row])
    else if (isHeld === true) return false
    else holdRow(message, [], name, arrival)
    return true
  }

  const rowText = ({ text }: PersonMessage): string =>
    claudeAtLeast(MOD_NOTED_ROW_CLAUDE_VERSION) ? personRow(text) : text

  const rowOf = (
    message: WatchedRow["message"],
    content: readonly ModContentBlock[],
    name: WriteName | undefined,
    arrival: Arrival,
  ): Omit<WatchedRow, "isHeld" | "isStored"> => ({
    arrival,
    content: message.kind === "person" ? [{ type: "text", text: rowText(message) }] : content,
    isOpen: true,
    message,
    ...(name === undefined ? {} : { name }),
  })

  const isPromptOut = (): boolean => [...turnPrompts].some(({ dropped }) => !dropped)

  const isBehindPrompt = (): boolean => prompting || awaitedRows.length > 0

  const placeOf = (
    during: string | undefined,
  ): Pick<WatchedRow, "isHeld" | "isLeft" | "turnId"> => {
    const turnId = turn ?? (prompting ? undefined : ending)
    const mayBeGone = during !== undefined && during !== turn && during === aborted
    const isNoted = claudeAtLeast(MOD_NOTED_ROW_CLAUDE_VERSION)
    return {
      isHeld: mayBeGone && !isNoted && answerRow === undefined,
      isLeft: mayBeGone && isNoted,
      ...(turnId === undefined ? {} : { turnId }),
    }
  }

  const watch = (key: string, row: WatchedRow): void => {
    watched.set(key, row)
    const cards = [...watched.values()].filter(
      ({ isOpen, message, name }) => isOpen && message.kind === "card" && name?.isRecorded !== true,
    )
    settleRows(cards.slice(0, Math.max(0, cards.length - OPEN_CARDS_MAX)), "let go")
  }

  const writeRow = (
    engine: WriterHost,
    message: WatchedRow["message"],
    content: readonly ModContentBlock[],
    name: WriteName | undefined,
    from: { readonly dropped?: TurnPrompt; readonly waiting?: UnwrittenMessage | undefined } = {},
  ): Promise<MessageResult> => {
    const { dropped, waiting } = from
    const session = sessionsEnded
    const row = rowOf(message, content, name, dropped?.arrival ?? arrived())
    const stamp = messageStamp(message)
    const isWithdrawn = (): boolean =>
      waiting?.isWithdrawn === true || (dropped !== undefined && !turnPrompts.has(dropped))
    const write = async (named?: (uuid: string) => Promise<unknown>): Promise<MessageResult> => {
      const stored = await appendRow(
        engine,
        row.content,
        (answer, during) => {
          if (answer.deny !== undefined) return answer
          if (named === undefined) report(answer, stamp)
          if (session !== sessionsEnded) return answer
          const place = placeOf(during)
          watch(answer.uuid, {
            ...row,
            ...place,
            mayStand: place.isHeld,
            id: answer.uuid,
            uuid: answer.uuid,
            isStored: turn === undefined,
            awaitsAnswer: turn !== undefined && !isAnswered,
            isBelowPrompt: turn === undefined && isBehindPrompt(),
          })
          const mayWake = place.turnId === undefined && isIdleByItself() && !prompting
          if (mayWake && dropped === undefined) {
            pointAtUnread((uuid) => uuid === answer.uuid)
          }
          return answer
        },
        () => isWithdrawn() || session !== sessionsEnded,
        stamp.dispatchMessageId,
        waiting,
      )
      if (stored === undefined) return isWithdrawn() ? WITHDRAWN : FOR_AN_ENDED_SESSION
      if (stored.deny !== undefined) return { deny: stored.deny, as: "row" }
      if (named !== undefined) {
        await named(stored.uuid)
        report(stored, stamp)
      }
      return { as: "row", uuid: stored.uuid, waits: true }
    }
    return writeAttributed(name, isWithdrawn, write, {
      waiting,
      ...(dropped === undefined ? {} : { goesAnew: () => goesAnew(engine, dropped) }),
    })
  }

  const holdRow = (
    message: ModUnreadMessage,
    content: readonly ModContentBlock[],
    name: WriteName | undefined,
    arrival = arrived(),
    isKept = false,
  ): string => {
    const key = `held-${arrival.at.toString(36)}-${arrival.order}`
    ;(globalThis as unknown as { __trace?: (x: unknown) => void }).__trace?.(["hold", key, isKept, turn?.slice(0, 6)])
    watch(key, {
      ...rowOf(message, content, name, arrival),
      isHeld: true,
      isKept,
      isStored: false,
      awaitsAnswer: turn !== undefined && !isAnswered,
      ...(message.kind === "card" ? { id: key } : {}),
      ...(turn === undefined ? {} : { turnId: turn }),
    })
    return key
  }

  const isDue = (row: WatchedRow | StoredPrompt): boolean => isAnswered || row.awaitsAnswer !== true

  const standingLeft = async (engine: WriterHost | undefined): Promise<readonly WatchedRow[]> => {
    const standing: WatchedRow[] = []
    for (const [uuid, row] of [...watched]) {
      if (row.isLeft !== true) continue
      const stands = await engine?.rowStands(uuid)
      if (stands === false) hold(row)
      else if (stands === true || !claudeAtLeast(MOD_NOTED_ROW_CLAUDE_VERSION)) standing.push(row)
    }
    return standing
  }

  const entering = new Set<string>()
  const writeRows = async (
    engine: WriterHost,
    rows: readonly (readonly [string, WatchedRow])[],
    isBelowPrompt: () => boolean,
  ): Promise<void> => {
    const session = sessionsEnded
    for (const [key, row] of rows) {
      const isOver = (): boolean =>
        session !== sessionsEnded || row.isStopped === true || !watched.has(key)
      const stamp = messageStamp(row.message)
      const write = async (named?: (uuid: string) => Promise<unknown>): Promise<void> => {
        const { mayStand = false } = row
        const stored = await appendRow(
          engine,
          row.content,
          (answer, during) => {
            if (answer.deny !== undefined) row.mayStand = mayStand
            if (answer.deny !== undefined || session !== sessionsEnded) return undefined
            if (named === undefined) report(answer, stamp)
            if (!watched.delete(key)) return undefined
            const id = row.id ?? answer.uuid
            if (row.isStopped === true) {
              settleRows([{ ...row, id, uuid: answer.uuid }], "let go")
              return answer
            }
            const place = placeOf(during)
            watched.set(answer.uuid, {
              ...row,
              ...place,
              id,
              uuid: answer.uuid,
              isStored: during === undefined,
              mayStand: mayStand || place.isHeld,
              awaitsAnswer: turn !== undefined && !isAnswered,
              isBelowPrompt: isBelowPrompt(),
              isRequested: false,
              isCarried: false,
            })
            ;(globalThis as unknown as { __trace?: (x: unknown) => void }).__trace?.(["row", answer.uuid.slice(0, 13), turn?.slice(0, 6), during?.slice(0, 6), ending?.slice(0, 6), prompting, place])
            return answer
          },
          () => {
            if (isOver()) return true
            row.mayStand = true
            return false
          },
          stamp.dispatchMessageId,
        )
        if (named === undefined || stored === undefined) return
        await named(stored.uuid)
        report(stored, stamp)
      }
      entering.add(key)
      const { message } = row
      const goes = (): boolean => message.kind !== "status" && goesAnew(engine, { ...row, message })
      const result = await writeAttributed(row.name, isOver, write, { goesAnew: goes }).catch(
        () => undefined,
      )
      entering.delete(key)
      if (session !== sessionsEnded) return
      if (result === ENDED) watched.delete(key)
      else if (row.isStopped === true && watched.delete(key)) settleRows([row], "let go")
    }
  }

  const heldRows = (isDue: (key: string, row: WatchedRow) => boolean): [string, WatchedRow][] =>
    [...watched]
      .filter(([key, row]) => row.isHeld && isDue(key, row))
      .sort(([, one], [, other]) => one.arrival.order - other.arrival.order)

  const writeHeld = async (engine: WriterHost): Promise<void> => {
    if (noting !== undefined) await noting.promise
    const rows = heldRows((key, { isKept }) => isKept !== true && !entering.has(key))
    await writeRows(engine, rows, () => ending !== undefined && isBehindPrompt())
  }

  let handing = Promise.resolve()
  const handOver = (): Promise<void> => {
    const engine = options.engine()
    if (engine === undefined) return handing
    const kept = heldRows((_, { isKept }) => isKept === true)
    ;(globalThis as unknown as { __trace?: (x: unknown) => void }).__trace?.(["handOver", turn?.slice(0, 6), kept.length])
    for (const [key, row] of kept) {
      row.isKept = false
      entering.add(key)
    }
    handing = handing.then(async () => {
      if (noting !== undefined) await noting.promise
      await writeRows(engine, kept, () => turn === undefined && isBehindPrompt())
    })
    return handing
  }

  let writingHeld = Promise.resolve()
  const writeHeldRows = (): Promise<readonly WatchedRow[]> => {
    const engine = options.engine()
    const asked = writingHeld.then(() => standingLeft(engine))
    writingHeld = asked.then(async () => {
      if (engine !== undefined) await writeHeld(engine)
    })
    return asked
  }

  const endPrompt = async (engine: WriterHost, prompt: TurnPrompt): Promise<void> => {
    if (!turnPrompts.delete(prompt)) return
    if (prompt.name !== undefined) await remember(engine, prompt.name, { as: "prompt" })
  }

  const keepDropped = async (engine: WriterHost, prompt: TurnPrompt): Promise<void> => {
    if (!turnPrompts.has(prompt) || prompt.keeping) return
    if (turn === undefined && interrupted) {
      turnPrompts.delete(prompt)
      holdRow(prompt.message, [], prompt.name, prompt.arrival)
      return
    }
    prompt.keeping = true
    try {
      const result = await writeRow(engine, prompt.message, [], prompt.name, { dropped: prompt })
      if (result.deny !== undefined && result !== ENDED) {
        if (isIdleByItself() && turnPrompts.delete(prompt)) giveBack([prompt])
        return
      }
      turnPrompts.delete(prompt)
      if (turn === undefined && !prompting) pointAtUnread((_, row) => row.turnId === undefined)
    } catch {
    } finally {
      prompt.keeping = false
    }
  }

  const keepUnlessStopped = async (engine: WriterHost, prompt: TurnPrompt): Promise<void> => {
    if (!prompt.dropped) return
    if (turn !== undefined && prompt.turnId === turn) await sleep(STOPPED_PROMPTS_MS)
    const isStopping =
      prompt.withdrawing ||
      (withdrawal !== undefined &&
        withdrawal.turnId === prompt.turnId &&
        Date.now() < withdrawal.deadline)
    if (!isStopping) await keepDropped(engine, prompt)
  }

  const entersTurn = (): boolean =>
    (turn !== undefined || prompting) && claudeAtLeast(MOD_TURN_PROMPT_CLAUDE_VERSION)

  const enterTurn = (
    engine: WriterHost,
    message: PersonMessage,
    name: WriteName | undefined,
  ): void => {
    const session = sessionsEnded
    const arrival = arrived()
    const row = awaitRow(message.text, {
      stamp: messageStamp(message),
      prompt: {
        arrival,
        content: [],
        message,
        session,
        during: turn ?? ENTERS_NEXT_TURN,
      },
      ...(name === undefined ? {} : { name }),
    })
    const prompt: TurnPrompt = {
      arrival,
      message,
      answered: Promise.resolve(),
      dropped: false,
      keeping: false,
      withdrawing: false,
      ...(name === undefined ? {} : { name }),
      ...(turn === undefined ? {} : { turnId: turn }),
    }
    turnPrompts.add(prompt)
    prompt.answered = engine
      .submit({ text: message.text, asUser: true, wait: false })
      .then(
        ({ drop }) => drop === undefined,
        () => false,
      )
      .then((entered) => {
        if (entered && row.refusal() === undefined) {
          turnPrompts.delete(prompt)
          if (name !== undefined && row.isAwaited()) {
            enteredPrompts.set(name.key, { name, message })
          }
          void sleep(PROMPT_ROW_MS).then(row.drop)
          return
        }
        row.drop()
        prompt.dropped = true
      })
    void prompt.answered.then(() => keepUnlessStopped(engine, prompt))
    void row.settled.then((end) => {
      if (session !== sessionsEnded || turnPrompts.has(prompt)) return
      if (end === "refused" || end === "unsaved") holdRow(message, [], name, arrival)
      if (end !== "unseen" || name === undefined || !enteredPrompts.delete(name.key)) return
      if (goesBackUnseen(name)) giveBack([{ message, name }], true)
      else void remember(engine, name, { as: "prompt" })
    })
  }

  const writeNow = async (
    engine: WriterHost,
    args: ModCallArguments["session.message"],
    session: number,
    name: WriteName | undefined,
    waiting?: UnwrittenMessage,
  ): Promise<MessageResult> => {
    const note = noting
    if (note !== undefined) await note.promise
    const { message } = args
    if (message.kind === "person" && pointing !== undefined && !entersTurn()) await pointing
    const isLeft = args.sessionId !== undefined && (await options.isSessionOver(args.sessionId))
    if (message.kind === "status" && name === undefined) {
      const stored = await appendRow(
        engine,
        args.content,
        (answer) => {
          if (answer.deny === undefined) report(answer, { wrote: "message" })
          return answer
        },
        () => isLeft || session !== sessionsEnded,
      )
      if (stored === undefined) return STATUS_OF_AN_ENDED_SESSION
      return stored.deny === undefined
        ? { as: "row", uuid: stored.uuid }
        : { as: "row", deny: stored.deny }
    }
    if (isLeft || session !== sessionsEnded) return FOR_AN_ENDED_SESSION
    if (waiting?.isWithdrawn === true) return WITHDRAWN
    if (message.kind === "status") {
      return await writeRow(engine, message, args.content, name, { waiting })
    }
    if (message.kind === "person" && unread().length >= WITHDRAWABLE_MESSAGE_LIMIT) {
      return {
        as: "prompt",
        deny: `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`,
      }
    }
    if (message.kind === "person" && entersTurn()) {
      if (waiting !== undefined) unwritten.delete(waiting)
      enterTurn(engine, message, name)
      return { as: "prompt", waits: true }
    }
    if (turn === undefined && !prompting) {
      if (waiting !== undefined) unwritten.delete(waiting)
      const isPerson = message.kind === "person"
      const arrival = arrived()
      const sent = await submitPrompt(engine, message.text, isPerson, {
        stamp: messageStamp(message),
        prompt: { arrival, content: args.content, message, session },
        ...(name === undefined ? {} : { name }),
      })
      const row = await sent.row
      if (session !== sessionsEnded) return FOR_AN_ENDED_SESSION
      if (row === "refused") {
        if (sent.drop === undefined && turn === undefined) stopPrompting()
        return ROW_REFUSED
      }
      if (row === "unsaved" || (sent.drop === HOST_STOPPED && !isPerson)) {
        const uuid = holdRow(message, args.content, name, arrival)
        return isPerson ? { as: "prompt", waits: true } : { as: "row", uuid, waits: true }
      }
      if (sent.drop !== undefined) return { deny: sent.drop, as: "prompt" }
      if (row !== "unseen") return { as: "row", uuid: row.uuid, waits: true }
      return goesBackUnseen(name) ? { as: "prompt", mayBeSeen: true } : { as: "prompt" }
    }
    if (message.kind === "card" && turn !== undefined && options.cardKept !== undefined) {
      const uuid = holdRow(message, args.content, name, arrived(), true)
      options.cardKept()
      return { as: "row", uuid, waits: true }
    }
    return await writeRow(engine, message, args.content, name, { waiting })
  }

  const writeMessage = async (
    engine: WriterHost,
    args: ModCallArguments["session.message"],
    session = sessionsEnded,
    name?: WriteName,
  ): Promise<MessageResult> => {
    const { message } = args
    if (message.kind === "status" && name === undefined)
      return await writeNow(engine, args, session, name)
    const waiting: UnwrittenMessage = {
      ...(name === undefined ? {} : { name }),
      ...(message.kind === "person" ? { personMessageId: message.messageId } : {}),
      passed: Promise.withResolvers(),
      withdrawn: Promise.withResolvers(),
      isWithdrawn: false,
    }
    openWrites.add(waiting)
    unwritten.add(waiting)
    try {
      return await Promise.race([
        writeNow(engine, args, session, name, waiting),
        waiting.withdrawn.promise,
      ])
    } finally {
      openWrites.delete(waiting)
      unwritten.delete(waiting)
    }
  }

  const withdrawWaiting = (waiting: UnwrittenMessage): void => {
    unwritten.delete(waiting)
    waiting.isWithdrawn = true
    waiting.withdrawn.resolve(WITHDRAWN)
  }

  const standingWrite = (
    engine: WriterHost,
    { key, kind, token }: WriteName,
  ): RecordedWrite | undefined => {
    const isSame = (name: WriteName | undefined): boolean => {
      if (name?.key !== key) return false
      if (token !== undefined) Object.assign(name, { kind, token })
      return true
    }
    const isSentAnew = (name: WriteName | undefined): boolean =>
      token !== undefined && name?.token !== token && entersTurn()
    for (const prompt of turnPrompts) {
      const entersAnew = prompt.dropped && !prompt.keeping && isSentAnew(prompt.name)
      if (!isSame(prompt.name)) continue
      if (entersAnew) {
        turnPrompts.delete(prompt)
        return undefined
      }
      if (prompt.dropped && prompt.name?.isRecorded === true) void keepDropped(engine, prompt)
      return { as: "prompt", waits: true }
    }
    for (const [uuid, row] of watched) {
      const entersAnew = row.message.kind === "person" && isSentAnew(row.name)
      if (!row.isOpen || !isSame(row.name)) continue
      const startsTurn = turn === undefined && !prompting && !interrupted
      if (row.isHeld && !entering.has(uuid) && (startsTurn || entersAnew)) {
        watched.delete(uuid)
        break
      }
      if (row.id === undefined) return { as: "prompt", waits: true }
      return { as: "row", uuid: row.id, waits: true }
    }
    for (const [uuid, { name }] of storedPrompts) {
      if (isSame(name)) return { as: "row", uuid, waits: true }
    }
    return isSame(enteredPrompts.get(key)?.name) ? { as: "prompt", waits: true } : undefined
  }

  const earlierWrite = async (
    engine: WriterHost,
    { key, session }: WriteName,
    serverVerifiedAbsent: boolean,
  ): Promise<RecordedWrite | undefined> => {
    const storeKey = recordKey(key, session)
    const stored = recordedWrite(await engine.storeGet(storeKey).catch(() => undefined))
    if (stored === undefined || !serverVerifiedAbsent || writtenEvents.has(key)) return stored
    await engine.storeDelete(storeKey).catch(() => undefined)
    return undefined
  }

  const writeOnce = (
    engine: WriterHost,
    eventId: string,
    args: ModCallArguments["session.message"],
  ): Promise<MessageResult> => {
    const name = nameOf(eventId, args)
    const { key } = name
    const session = sessionsEnded
    const behind = writing.get(key)
    const run = (async (): Promise<MessageResult> => {
      if (behind !== undefined) await behind.catch(() => undefined)
      const known = name.isRecorded
        ? written.get(key)?.write
        : await earlierWrite(engine, name, args.serverVerifiedAbsent === true)
      const earlier = known ?? standingWrite(engine, name)
      if (earlier !== undefined) return earlier
      const result = await writeMessage(engine, args, session, name)
      if (result.deny !== undefined || result.waits === true) return result
      if (result.as === "prompt" && result.mayBeSeen === true) return result
      await remember(engine, name, result)
      return result
    })()
    writing.set(key, run)
    const settle = (): void => {
      if (writing.get(key) === run) writing.delete(key)
    }
    void run.then(settle, settle)
    return run
  }

  const leaveStop = (prompt: TurnPrompt): void => {
    prompt.withdrawing = false
    delete prompt.turnId
  }

  const droppedPrompts = async (
    prompts: readonly TurnPrompt[],
    deadline: number,
  ): Promise<TurnPrompt[]> => {
    if (prompts.length === 0) return []
    for (const prompt of prompts) prompt.withdrawing = true
    await Promise.race([
      Promise.all(prompts.map((prompt) => prompt.answered)),
      sleep(Math.max(0, deadline - Date.now())),
    ])
    const dropped = prompts.filter((prompt) => prompt.dropped && !prompt.keeping)
    for (const prompt of prompts) if (!dropped.includes(prompt)) leaveStop(prompt)
    return dropped
  }

  const commitWithdrawal = async (
    armed: ModCallArguments["session.withdraw"],
    turnId: string,
    engine: WriterHost,
  ): Promise<ModWithdrawal> => {
    const rows: [string, WatchedRow][] = []
    const inDoubt: WatchedRow[] = []
    const beingSaved: WatchedRow[] = []
    const withdrawn = new Set<string>()
    const saving = new Set([...appendedRows].map(({ id }) => id))
    const mayRun = new Set(saving)
    const answered = (): ModWithdrawal => ({
      token: armed.token,
      withdrawn: [...withdrawn].filter((id) => !mayRun.has(id)),
    })
    for (const entry of watched) {
      const [uuid, row] = entry
      if (!row.isOpen || row.turnId !== turnId || row.message.kind !== "person") continue
      if (row.isRequested === true) {
        inDoubt.push(row)
        mayRun.add(row.message.messageId)
        watched.delete(uuid)
        continue
      }
      if (row.isHeld && saving.has(row.message.messageId)) {
        row.isStopped = true
        beingSaved.push(row)
        continue
      }
      rows.push(entry)
      withdrawn.add(row.message.messageId)
    }
    settleRows(inDoubt, "let go")
    for (const { message } of enteredPrompts.values())
      if (message.kind === "person") mayRun.add(message.messageId)
    for (const id of armed.waiting) withdrawn.add(id)
    for (const waiting of unwritten) {
      if (waiting.personMessageId === undefined) continue
      withdrawWaiting(waiting)
      withdrawn.add(waiting.personMessageId)
    }
    const prompts = [...turnPrompts].filter((prompt) => prompt.turnId === turnId)
    const noted = [...beingSaved, ...rows.map(([, row]) => row)]
    if (noted.length === 0 && prompts.length === 0) return answered()

    const note = Promise.withResolvers<void>()
    noting = note
    const them = noted.length === 1 ? "it" : "them"
    const quoted = noted.map((row) => {
      const time = new Date(row.arrival.at).toISOString().slice(11, 19)
      const excerpt = row.message.text.trim().split(/\s+/u).slice(0, 12).join(" ")
      return `${time}Z ${JSON.stringify(excerpt)}`
    })
    let dropped: readonly TurnPrompt[] = []
    const finished = (): ModWithdrawal => {
      for (const prompt of dropped) {
        withdrawn.add(prompt.message.messageId)
        if (prompt.name?.isRecorded === true) turnPrompts.delete(prompt)
        else void endPrompt(engine, prompt)
      }
      const letGo = dropped.flatMap(({ message, name }) =>
        name?.token !== undefined && mayRun.has(message.messageId) ? [name.token] : [],
      )
      return { ...answered(), ...(letGo.length === 0 ? {} : { letGo }) }
    }
    const unnoted = (error: string): ModWithdrawal => {
      for (const prompt of dropped) {
        leaveStop(prompt)
        void keepDropped(engine, prompt)
      }
      return { token: armed.token, withdrawn: [], error }
    }
    try {
      dropped = await droppedPrompts(prompts, armed.deadline)
      for (const prompt of prompts)
        if (!dropped.includes(prompt)) mayRun.add(prompt.message.messageId)
      if (noted.length === 0) return finished()
      const text = `The person withdrew ${noted.length} ${noted.length === 1 ? "message" : "messages"} before you acted on ${them}: ${quoted.join("; ")}. Do not act on ${them} unless the person sends ${them} again.`
      const written = Promise.race([
        appendRow(engine, [{ type: "text", text }], (stored) => stored),
        sleep(UNANSWERED_ROW_MS).then((): never => {
          throw new Error("Claude Code gave no answer to the withdrawal note")
        }),
      ])
      if (rows.length === 0) {
        const ended = written.then(
          () => undefined,
          () => undefined,
        )
        noteUnderWay = ended
        void ended.then(() => {
          if (noteUnderWay === ended) noteUnderWay = undefined
        })
        return finished()
      }
      const answer = await written
      if (answer?.deny !== undefined) return unnoted(answer.deny)
      for (const [uuid] of rows) watched.delete(uuid)
      const unsure = rows.flatMap(([, row]) =>
        row.message.kind === "person" && mayRun.has(row.message.messageId) ? [row] : [],
      )
      settleRows(unsure, "let go")
      return finished()
    } catch {
      return unnoted("Claude Code did not append the withdrawal note")
    } finally {
      noting = undefined
      note.resolve()
    }
  }

  const askPlace = async (
    engine: WriterHost,
    uuid: string,
    answer: string,
  ): Promise<RowPlace | undefined> =>
    (await engine.placeOf(uuid, answer)) ?? (await engine.placeOf(uuid, answer))

  const isAboveAnswer = async (
    engine: WriterHost | undefined,
    uuid: string,
    answer: string | undefined,
  ): Promise<boolean> =>
    engine !== undefined &&
    answer !== undefined &&
    (await askPlace(engine, uuid, answer)) === "above"

  const keepOrHold = async (
    turnId: string,
    engine: WriterHost | undefined,
    mayWake: boolean,
  ): Promise<void> => {
    const isNoted = claudeAtLeast(MOD_NOTED_ROW_CLAUDE_VERSION)
    for (const [uuid, row] of [...watched]) {
      if (row.turnId !== turnId) continue
      if (!row.isHeld) {
        const stands = await engine?.rowStands(uuid)
        if (watched.get(uuid) !== row) continue
        if (stands ?? (isNoted || answerRow !== undefined || (row.isStored && isDue(row)))) {
          const isRead =
            row.name?.isRecorded !== true &&
            isAnswered &&
            row.isCarried === true &&
            (isNoted ? await isAboveAnswer(engine, uuid, answerRow) : row.isStored)
          row.isStored = true
          if (isRead) {
            readRows([row])
            continue
          }
          row.isLeft = true
        } else {
          row.mayStand ||= stands === undefined
          hold(row)
        }
      }
      if (!mayWake) delete row.turnId
    }
  }

  const leavePrompts = (turnId: string, reason: ModTurnReason): void => {
    for (const [uuid, prompt] of storedPrompts) {
      if (prompt.turnId !== turnId) continue
      delete prompt.turnId
      if (reason !== "aborted" && prompt.isCarried === true) continue
      storedPrompts.delete(uuid)
      watch(uuid, {
        ...rowOf(prompt.message, prompt.content, prompt.name, prompt.arrival),
        id: uuid,
        uuid,
        isHeld: false,
        isStored: reason !== "aborted",
        awaitsAnswer: prompt.awaitsAnswer === true,
        isRequested: prompt.isRequested === true,
        isCarried: prompt.isCarried === true,
        turnId,
      })
    }
  }

  const settleAnswered = async (turnId: string, engine: WriterHost | undefined): Promise<void> => {
    const hasAnswer = (row: WatchedRow | StoredPrompt): boolean =>
      row.awaitsAnswer === true && row.isCarried === true
    settlePrompts([...storedPrompts].filter(([, prompt]) => hasAnswer(prompt)))
    const isNoted = claudeAtLeast(MOD_NOTED_ROW_CLAUDE_VERSION)
    const answer = answerRow
    for (const [uuid, row] of [...watched]) {
      if (row.turnId !== turnId || !hasAnswer(row)) continue
      if (isNoted ? await isAboveAnswer(engine, uuid, answer) : row.isStored) readRows([row])
    }
  }

  const askOnceMore = async (engine: WriterHost | undefined): Promise<void> => {
    if (![...watched.values()].some(isInDoubt)) return
    countRows((await standingLeft(engine)).filter(isInDoubt))
    if (engine !== undefined) await writeHeld(engine)
  }

  const checkCounted = async (
    turnId: string,
    engine: WriterHost | undefined,
    answer: string | undefined,
  ): Promise<void> => {
    const rows = [...counted]
    const session = sessionsEnded
    counted.clear()
    if (engine === undefined || answer === undefined) return
    if (!claudeAtLeast(MOD_NOTED_ROW_CLAUDE_VERSION)) return
    for (const [uuid, row] of rows) {
      const place = await askPlace(engine, uuid, answer)
      if (session !== sessionsEnded) return
      if (place === "above" || place === "gone") continue
      watched.set(uuid, Object.assign(row, { turnId, isCarried: false, isLeft: false }))
    }
  }

  const turnEnded = async (
    turnId: string,
    reason: ModTurnReason,
  ): Promise<ModWithdrawal | undefined> => {
    if (turn === turnId) turn = undefined
    ending = turnId
    if (reason === "aborted") aborted = turnId
    const armed = withdrawal?.turnId === turnId ? withdrawal : undefined
    if (armed !== undefined) withdrawal = undefined
    const engine = options.engine()
    const answer = reason === "aborted" || reason === "error" ? undefined : answerRow
    const mayWake = reason !== "aborted" || abortsItself
    interrupted = !mayWake
    readStep = undefined
    leavePrompts(turnId, reason)
    const leaveTurn = (): Promise<void> => {
      writingHeld = writingHeld
        .then(() =>
          reason === "aborted" ? keepOrHold(turnId, engine, mayWake) : askOnceMore(engine),
        )
        .then(() => checkCounted(turnId, engine, answer))
        .then(giveBackHeld)
      return writingHeld
    }
    if (
      armed === undefined ||
      reason !== "aborted" ||
      Date.now() >= armed.deadline ||
      engine === undefined
    ) {
      for (const prompt of turnPrompts) {
        if (prompt.turnId !== turnId) continue
        delete prompt.turnId
        if (prompt.dropped && engine !== undefined) void keepDropped(engine, prompt)
      }
      if (isAnswered && reason !== "aborted") await settleAnswered(turnId, engine)
      await leaveTurn()
      return undefined
    }
    const stop = commitWithdrawal(armed, turnId, engine)
    committed = { token: armed.token, stop }
    const ended = await stop
    await leaveTurn()
    return ended
  }

  return {
    writeMessage: (engine, args) => writeMessage(engine, args),
    writeOnce,
    turnStarted: (turnId: string): void => {
      turn = turnId
      ending = undefined
      turnsStarted += 1
      interrupted = false
      abortsItself = false
      answerRow = undefined
      isAnswered = false
      prompting = false
      promptEpoch += 1
      for (const row of watched.values()) {
        row.turnId ??= turnId
        row.awaitsAnswer = row.isBelowPrompt === true
        row.isBelowPrompt = false
        row.isCarried = false
        if (row.quote === "dropped") delete row.quote
      }
      for (const prompt of storedPrompts.values()) {
        prompt.turnId ??= turnId
        prompt.awaitsAnswer = false
        prompt.isCarried = false
      }
      for (const prompt of turnPrompts) prompt.turnId ??= turnId
    },
    turnEnded,
    pointAtTurnEnd: (turnId): void => {
      if (ending === turnId) ending = undefined
      if (!interrupted && !isPromptOut()) {
        pointAtUnread((_, row) => row.turnId === turnId, true)
        return
      }
      for (const row of watched.values()) if (row.turnId === turnId) delete row.turnId
    },
    stepBegins: (): (() => void) => {
      ;(globalThis as unknown as { __trace?: (x: unknown) => void }).__trace?.(["step", turn?.slice(0, 6), [...watched].map(([k, r]) => [k.slice(0, 13), JSON.stringify(r.content).slice(-60), r.isHeld, r.isKept, r.turnId?.slice(0, 6), r.isStored, r.isRequested, r.isCarried, r.isLeft, r.quote, r.isOpen])])
      const begun: (StoredPrompt | WatchedRow)[] = [...storedPrompts.values()]
      const prompts = [...storedPrompts].filter(([, prompt]) => isDue(prompt))
      const rows = [...watched.values()].filter((row) => {
        if (row.isHeld || (row.turnId !== turn && row.turnId !== undefined)) return false
        begun.push(row)
        return isDue(row)
      })
      for (const message of begun) message.isRequested = true
      const left = rows.filter((row) => row.isLeft === true)
      const asked = writeHeldRows()
      const read = (): void => {
        if (readStep !== read) return
        readStep = undefined
        for (const message of begun) message.isCarried = true
        settlePrompts(prompts)
        countRows(rows.filter((row) => !left.includes(row)))
        void asked.then((standing) => countRows(standing.filter((row) => left.includes(row))))
      }
      readStep = read
      return read
    },
    responded: (uuid): void => {
      answerRow = uuid
    },
    modelAnswered: (): void => {
      isAnswered = true
    },
    promptEnters: (): Promise<void> => {
      ending = undefined
      void writeHeldRows()
      return writingHeld
    },
    sessionEnded: (): void => {
      sessionsEnded += 1
      ending = undefined
      interrupted = false
      readStep = undefined
      watched.clear()
      counted.clear()
      turnPrompts.clear()
      storedPrompts.clear()
      enteredPrompts.clear()
      unseenPrompts.clear()
      written.clear()
      entering.clear()
      for (const waiting of awaitedRows) {
        waiting.isForeign = true
        waiting.settle("unseen")
      }
    },
    claimRow(content) {
      const claimed = claimAwaited(content, false)
      if (claimed?.name !== undefined && claimed.prompt !== undefined) {
        const { name, prompt } = claimed
        enteredPrompts.set(name.key, { name, message: prompt.message })
      }
      return claimed
    },
    rowStored({ name, prompt, quoted = [], settle }, uuid) {
      if (name !== undefined) enteredPrompts.delete(name.key)
      for (const row of rowsOf(quoted)) row.quote = "stands"
      if (prompt?.session === sessionsEnded) storePrompt(uuid, prompt, name)
      settle?.({ uuid })
    },
    rowRefused({ name, settle }, refusal) {
      if (name !== undefined) enteredPrompts.delete(name.key)
      settle?.(refusal)
    },
    attributeLine,
    isNeeded: ({ quoted }) =>
      quoted === undefined || rowsOf(quoted).some(({ quote }) => quote !== "stands"),
    appends: (content) => [...appendedRows].some(({ text }) => text === contentText(content)),
    claimForeignRow: (content) => claimAwaited(content, true) !== undefined,
    abortsTurn: () => {
      abortsItself = true
    },
    turn: () => turn,
    keepsCards: () => [...watched.values()].some(({ isKept }) => isKept === true),
    handOver,
    isStopArmed: () =>
      withdrawal !== undefined && withdrawal.turnId === turn && Date.now() < withdrawal.deadline,
    idle: () =>
      turn === undefined &&
      !prompting &&
      noting === undefined &&
      [...turnPrompts].every(({ dropped }) => dropped),
    unread,
    personAppend: () => personAppending,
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
    takeBack({ eventId, forRepeat, messageId, recordName, sessionId = options.sessionId() }) {
      const { key } = recordedName(sessionId, eventId, messageId, recordName)
      const isNamed = ({ name }: { readonly name?: WriteName }): boolean => name?.key === key
      const last = written.get(key)
      const hasRow = last?.write.as === "row" && !last.isLetGo
      if (forRepeat === true) {
        const write = [...openWrites].find(isNamed)
        if (write !== undefined && !unwritten.has(write)) write.passed.resolve()
        const followed = [...turnPrompts, ...watched.values(), ...storedPrompts.values()]
        const isFollowed = hasRow || enteredPrompts.has(key) || followed.some(isNamed)
        return write !== undefined || isFollowed ? "seen" : "not-known"
      }
      const waiting = [...unwritten].find(isNamed)
      if (waiting !== undefined) {
        withdrawWaiting(waiting)
        return "withdrawn"
      }
      const prompt = [...turnPrompts].find(isNamed)
      if (prompt !== undefined) {
        if (!prompt.dropped || prompt.keeping) return "not-known"
        turnPrompts.delete(prompt)
        return "withdrawn"
      }
      for (const [uuid, row] of watched) {
        if (!isNamed(row)) continue
        if (!row.isHeld) return "seen"
        if (row.mayStand === true) return "not-known"
        watched.delete(uuid)
        return "withdrawn"
      }
      if ([...storedPrompts.values()].some(isNamed)) return "seen"
      return hasRow ? "seen" : "not-known"
    },
    notePending: () => noting?.promise ?? noteUnderWay,
    pointerPending: () => pointing,
    async recordedRow(engine, eventId) {
      const stored = recordedWrite(await engine.storeGet(recordKey(eventId)))
      return stored?.as === "row" ? stored.uuid : undefined
    },
    composerStored({ attempt, attributionToken, eventId, messageId, text }, uuid) {
      const message: PersonMessage = {
        kind: "person",
        messageId,
        text,
        ...(attempt === undefined ? {} : { attempt }),
      }
      const name =
        eventId === undefined
          ? undefined
          : nameOf(eventId, {
              message,
              ...(attributionToken === undefined ? {} : { attributionToken }),
            })
      storePrompt(uuid, { arrival: arrived(), content: [], message, session: sessionsEnded }, name)
    },
  }
}

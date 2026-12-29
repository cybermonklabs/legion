import type {
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendResult,
} from "claude-code"
import {
  HOST_STOPPED,
  MOD_NOTED_ROW_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallArguments,
  type ModCallResults,
  type ModContentBlock,
  type ModEvent,
  type ModTurnReason,
  type ModUnreadMessage,
  type ModWithdrawal,
  modVersionAtLeast,
  personRow,
  unreadRowPrompt,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "./mod-protocol"

const PROMPT_ROW_MS = 2_000

const TURN_START_MS = 2_000

const STOPPED_PROMPTS_MS = 500

const OPEN_CARDS_MAX = 8

const FOR_AN_ENDED_SESSION = { as: "prompt", waits: true } as const

const CARD_RECORD_MAX = 256

const CARD_KEY_PREFIX = "message:"

export interface WriterHost {
  readonly append: (args: SessionAppendArgs) => Promise<SessionAppendResult>
  readonly submit: (args: PromptSubmitArgs) => Promise<PromptSubmitResult>
  readonly rowStands: (uuid: string) => Promise<boolean | undefined>
  readonly storeGet: (key: string) => Promise<unknown>
  readonly storeSet: (key: string, value: unknown) => Promise<void>
  readonly storeDelete: (key: string) => Promise<void>
  readonly storeKeys: () => Promise<string[]>
}

interface Arrival {
  readonly at: number
  readonly order: number
}

interface WatchedRow {
  turnId?: string
  missesRequest?: boolean
  readonly arrival: Arrival
  readonly content: readonly ModContentBlock[]
  readonly eventId?: string
  readonly id?: string
  readonly message: ModUnreadMessage
  isHeld: boolean
  isOpen: boolean
  isStored: boolean
}

type PersonMessage = Extract<ModUnreadMessage, { readonly kind: "person" }>

interface TurnPrompt {
  readonly arrival: Arrival
  turnId?: string
  readonly eventId?: string
  readonly message: PersonMessage
  answered: Promise<void>
  dropped: boolean
  keeping: boolean
  withdrawing: boolean
}

export interface RowStamp {
  readonly wrote: "message" | "pointer"
  readonly dispatchMessageId?: string
}

interface AwaitedRow {
  readonly text: string
  readonly stamp: RowStamp
  readonly eventId?: string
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

function messageStamp(message: ModUnreadMessage): RowStamp {
  const id = message.kind === "person" ? message.messageId : message.dispatchMessageId
  return { wrote: "message", ...(id === undefined ? {} : { dispatchMessageId: id }) }
}

export interface MessageWriterOptions {
  readonly claudeVersion: () => string | undefined
  readonly engine: () => WriterHost | undefined
  readonly send: (event: ModEvent) => void
  readonly sleep: (ms: number) => Promise<void>
  readonly sessionId: () => string | undefined
  readonly isSessionOver: (sessionId: string) => Promise<boolean>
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
  readonly responded: () => void
  readonly promptEnters: () => Promise<void>
  readonly stepRequested: () => void
  readonly sessionEnded: () => void
  readonly claimRow: (content: readonly ModContentBlock[], uuid: string) => RowStamp | undefined
  readonly appends: (content: readonly ModContentBlock[]) => boolean
  readonly claimForeignRow: (content: readonly ModContentBlock[]) => boolean
  readonly turn: () => string | undefined
  readonly idle: () => boolean
  readonly unread: () => string[]
  readonly withdraw: (args: ModCallArguments["session.withdraw"]) => boolean
  readonly cancelWithdrawal: (token: string) => Promise<ModCallResults["session.withdraw-cancel"]>
  readonly notePending: () => Promise<void> | undefined
  readonly rememberPrompt: (engine: WriterHost, eventId: string) => Promise<void>
  readonly pointerPending: () => Promise<void> | undefined
}

function contentText(content: readonly ModContentBlock[]): string {
  return content.map(({ text }) => (typeof text === "string" ? text : "")).join("\n")
}

export function createMessageWriter(options: MessageWriterOptions): MessageWriter {
  const { send, sleep } = options
  let turn: string | undefined
  let prompting = false
  let promptEpoch = 0
  let sessionsEnded = 0
  let interrupted = false
  let responded = false
  let requested = false
  let arrivals = 0
  const watched = new Map<string, WatchedRow>()
  const turnPrompts = new Set<TurnPrompt>()
  const awaitedRows: AwaitedRow[] = []
  let withdrawal: ModCallArguments["session.withdraw"] | undefined
  let committed: { readonly token: string; readonly stop: Promise<ModWithdrawal> } | undefined
  let noting: PromiseWithResolvers<void> | undefined
  let pointing: Promise<void> | undefined
  const writing = new Map<string, Promise<void>>()
  const writtenEvents = new Set<string>()
  const storedPrompts = new Map<string, { turnId?: string; readonly eventId?: string }>()
  const enteredEvents = new Set<string>()
  const appendedRows = new Set<{ readonly text: string }>()

  const arrived = (): Arrival => ({ at: Date.now(), order: ++arrivals })

  const claudeAtLeast = (minimum: string): boolean =>
    modVersionAtLeast(options.claudeVersion() ?? "", minimum)

  const recordKey = (eventId: string): string =>
    `${CARD_KEY_PREFIX}${options.sessionId() ?? ""}:${eventId}`

  const remember = async (
    engine: WriterHost,
    eventId: string,
    write: RecordedWrite,
  ): Promise<void> => {
    writtenEvents.add(eventId)
    try {
      await engine.storeSet(recordKey(eventId), write)
      const keys = (await engine.storeKeys()).filter((key) => key.startsWith(CARD_KEY_PREFIX))
      for (const old of keys.slice(0, keys.length - CARD_RECORD_MAX)) {
        await engine.storeDelete(old)
      }
    } catch {}
  }

  const awaitRow = (
    text: string,
    stamp: RowStamp,
    eventId?: string,
  ): { readonly drop: () => void; readonly isAwaited: () => boolean } => {
    const waiting: AwaitedRow = {
      text,
      stamp,
      isForeign: false,
      ...(eventId === undefined ? {} : { eventId }),
    }
    awaitedRows.push(waiting)
    const drop = (): void => {
      const at = awaitedRows.indexOf(waiting)
      if (at !== -1) awaitedRows.splice(at, 1)
    }
    return { drop, isAwaited: () => awaitedRows.includes(waiting) }
  }

  const claimAwaited = (
    content: readonly ModContentBlock[],
    isForeign: boolean,
  ): AwaitedRow | undefined => {
    const text = contentText(content)
    let found: AwaitedRow | undefined
    for (const waiting of awaitedRows) {
      if (!text.includes(waiting.text)) continue
      if (found === undefined || waiting.text.length > found.text.length) found = waiting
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
      for (const { eventId, id } of open) {
        if (eventId === undefined || id === undefined) continue
        await remember(engine, eventId, { as: "row", uuid: id })
      }
    })()
  }

  const settlePrompts = (carries: (turnId: string | undefined) => boolean): void => {
    const read = [...storedPrompts].filter(([, { turnId }]) => carries(turnId))
    if (read.length === 0) return
    for (const [uuid] of read) storedPrompts.delete(uuid)
    send({ kind: "rows-read", uuids: read.map(([uuid]) => uuid) })
    const engine = options.engine()
    if (engine === undefined) return
    for (const [, { eventId }] of read) {
      if (eventId !== undefined) void remember(engine, eventId, { as: "prompt" })
    }
  }

  const unread = (): string[] => {
    const ids = new Set<string>()
    for (const row of watched.values()) {
      if (row.message.kind === "person") ids.add(row.message.messageId)
    }
    for (const prompt of turnPrompts) ids.add(prompt.message.messageId)
    return [...ids]
  }

  const pointAtUnread = (leaves: (uuid: string, row: WatchedRow) => boolean): void => {
    const unread: [string, WatchedRow][] = []
    for (const entry of watched) {
      const [uuid, row] = entry
      if (row.isHeld || !leaves(uuid, row)) continue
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
  ): Promise<{ readonly drop?: string; readonly isForeign: boolean }> => {
    prompting = true
    const session = sessionsEnded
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
      return { drop: answer.drop, isForeign: session !== sessionsEnded }
    }
    void sleep(PROMPT_ROW_MS).then(row.drop)
    guardTurnStart()
    return { isForeign: session !== sessionsEnded }
  }

  const pointAt = (rows: readonly [string, WatchedRow][]): void => {
    const engine = options.engine()
    if (engine === undefined) return
    const run = async (): Promise<void> => {
      const { drop, isForeign } = await submitPrompt(
        engine,
        unreadRowPrompt(rows.map(([, row]) => row.message)),
        false,
        { wrote: "pointer" },
      )
      if (drop !== undefined || isForeign) return
      const quoted = rows.filter(([, row]) => row.message.kind === "card")
      for (const [uuid] of quoted) watched.delete(uuid)
      settleRows(quoted.map(([, row]) => row))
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
    const row = { text: contentText(content) }
    appendedRows.add(row)
    const answer = await engine
      .append({ message: { type: "user", content } })
      .finally(() => appendedRows.delete(row))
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

  const rowText = ({ text }: PersonMessage): string =>
    claudeAtLeast(MOD_NOTED_ROW_CLAUDE_VERSION) ? personRow(text) : text

  const rowOf = (
    message: ModUnreadMessage,
    content: readonly ModContentBlock[],
    eventId: string | undefined,
    arrival: Arrival,
  ): Omit<WatchedRow, "isHeld" | "isStored"> => ({
    arrival,
    content: message.kind === "person" ? [{ type: "text", text: rowText(message) }] : content,
    isOpen: true,
    message,
    ...(eventId === undefined ? {} : { eventId }),
  })

  const watch = (key: string, row: WatchedRow): void => {
    watched.set(key, row)
    const cards = [...watched.values()].filter(
      (each) => each.isOpen && each.message.kind === "card",
    )
    settleRows(cards.slice(0, Math.max(0, cards.length - OPEN_CARDS_MAX)), "let go")
  }

  const writeRow = async (
    engine: WriterHost,
    message: ModUnreadMessage,
    content: readonly ModContentBlock[],
    eventId: string | undefined,
    dropped?: TurnPrompt,
  ): Promise<ModCallResults["session.message"]> => {
    const session = sessionsEnded
    const row = rowOf(message, content, eventId, dropped?.arrival ?? arrived())
    const written = await appendRow(engine, row.content, messageStamp(message))
    if (written.deny !== undefined) return written
    if (session === sessionsEnded) {
      watch(written.uuid, {
        ...row,
        id: written.uuid,
        isHeld: false,
        isStored: turn === undefined,
        missesRequest: turn !== undefined && !requested,
        ...(turn === undefined ? {} : { turnId: turn }),
      })
      if (turn === undefined && !prompting && dropped === undefined) {
        pointAtUnread((uuid) => uuid === written.uuid)
      }
    }
    return { ...written, waits: true }
  }

  const holdRow = (
    message: ModUnreadMessage,
    content: readonly ModContentBlock[],
    eventId: string | undefined,
    arrival = arrived(),
  ): string => {
    const key = `held-${arrival.at.toString(36)}-${arrival.order}`
    watch(key, {
      ...rowOf(message, content, eventId, arrival),
      isHeld: true,
      isStored: false,
      ...(message.kind === "card" ? { id: key } : {}),
    })
    return key
  }

  const writeHeld = async (engine: WriterHost): Promise<void> => {
    if (noting !== undefined) await noting.promise
    const session = sessionsEnded
    const rows = [...watched]
      .filter(([, { isHeld }]) => isHeld)
      .sort(([, one], [, other]) => one.arrival.order - other.arrival.order)
    for (const [key, row] of rows) {
      const during = turn
      const written = await appendRow(engine, row.content, messageStamp(row.message)).catch(
        () => undefined,
      )
      if (session !== sessionsEnded) return
      if (written === undefined || written.deny !== undefined || !watched.delete(key)) continue
      watched.set(written.uuid, {
        ...row,
        id: row.id ?? written.uuid,
        isHeld: during !== undefined && turn !== during,
        isStored: during === undefined,
        missesRequest: turn !== undefined && !requested,
        ...(turn === undefined ? {} : { turnId: turn }),
      })
    }
  }

  let writingHeld = Promise.resolve()
  const writeHeldRows = (): Promise<void> => {
    const engine = options.engine()
    if (engine === undefined) return writingHeld
    writingHeld = writingHeld.then(() => writeHeld(engine))
    return writingHeld
  }

  const endPrompt = async (engine: WriterHost, prompt: TurnPrompt): Promise<void> => {
    if (!turnPrompts.delete(prompt)) return
    if (prompt.eventId !== undefined) await remember(engine, prompt.eventId, { as: "prompt" })
  }

  const keepDropped = async (engine: WriterHost, prompt: TurnPrompt): Promise<void> => {
    if (!turnPrompts.has(prompt) || prompt.keeping) return
    if (turn === undefined && interrupted) {
      turnPrompts.delete(prompt)
      holdRow(prompt.message, [], prompt.eventId, prompt.arrival)
      return
    }
    prompt.keeping = true
    try {
      const written = await writeRow(engine, prompt.message, [], prompt.eventId, prompt)
      if (written.deny !== undefined) return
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

  const enterTurn = (
    engine: WriterHost,
    message: PersonMessage,
    eventId: string | undefined,
  ): void => {
    const row = awaitRow(message.text, messageStamp(message), eventId)
    const prompt: TurnPrompt = {
      arrival: arrived(),
      message,
      answered: Promise.resolve(),
      dropped: false,
      keeping: false,
      withdrawing: false,
      ...(eventId === undefined ? {} : { eventId }),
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
        if (entered) {
          turnPrompts.delete(prompt)
          if (eventId !== undefined && row.isAwaited()) enteredEvents.add(eventId)
          void sleep(PROMPT_ROW_MS).then(() => {
            row.drop()
            if (eventId === undefined || !enteredEvents.delete(eventId)) return
            void remember(engine, eventId, { as: "prompt" })
          })
          return
        }
        row.drop()
        prompt.dropped = true
      })
    void prompt.answered.then(() => keepUnlessStopped(engine, prompt))
  }

  const writeMessage = async (
    engine: WriterHost,
    args: ModCallArguments["session.message"],
    session = sessionsEnded,
  ): Promise<ModCallResults["session.message"]> => {
    const note = noting
    if (note !== undefined) await note.promise
    const { message } = args
    if (message.kind === "status")
      return await appendRow(engine, args.content, { wrote: "message" })
    const entersTurn = (): boolean =>
      (turn !== undefined || prompting) && claudeAtLeast(MOD_TURN_PROMPT_CLAUDE_VERSION)
    if (message.kind === "person" && pointing !== undefined && !entersTurn()) await pointing
    if (args.sessionId !== undefined && (await options.isSessionOver(args.sessionId))) {
      return FOR_AN_ENDED_SESSION
    }
    if (session !== sessionsEnded) return FOR_AN_ENDED_SESSION
    if (message.kind === "person" && unread().length >= WITHDRAWABLE_MESSAGE_LIMIT) {
      return {
        as: "prompt",
        deny: `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`,
      }
    }
    if (message.kind === "person" && entersTurn()) {
      enterTurn(engine, message, args.eventId)
      return { as: "prompt", waits: true }
    }
    const stamp = messageStamp(message)
    if (turn === undefined && !prompting) {
      const sent = await submitPrompt(engine, message.text, message.kind === "person", stamp)
      if (sent.isForeign) return FOR_AN_ENDED_SESSION
      if (sent.drop === undefined) return { as: "prompt" }
      if (sent.drop !== HOST_STOPPED || message.kind === "person") {
        return { deny: sent.drop, as: "prompt" }
      }
      const uuid = holdRow(message, args.content, args.eventId)
      return { as: "row", uuid, waits: true }
    }
    return await writeRow(engine, message, args.content, args.eventId)
  }

  const standingWrite = (eventId: string): RecordedWrite | undefined => {
    for (const prompt of turnPrompts) {
      if (prompt.eventId === eventId) return { as: "prompt", waits: true }
    }
    for (const row of watched.values()) {
      if (row.eventId !== eventId || !row.isOpen) continue
      if (row.id === undefined) return { as: "prompt", waits: true }
      return { as: "row", uuid: row.id, waits: true }
    }
    for (const [uuid, prompt] of storedPrompts) {
      if (prompt.eventId === eventId) return { as: "row", uuid, waits: true }
    }
    return enteredEvents.has(eventId) ? { as: "prompt", waits: true } : undefined
  }

  const writeOnce = (
    engine: WriterHost,
    eventId: string,
    args: ModCallArguments["session.message"],
  ): Promise<ModCallResults["session.message"]> => {
    const settle = Promise.withResolvers<ModCallResults["session.message"]>()
    const session = sessionsEnded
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
            args.serverVerifiedAbsent === true &&
            !writtenEvents.has(eventId)
          ) {
            await engine.storeDelete(recordKey(eventId)).catch(() => undefined)
            recorded = undefined
          }
          if (
            recorded !== undefined &&
            !writtenEvents.has(eventId) &&
            recorded.as === "row" &&
            typeof recorded.uuid === "string"
          ) {
            const stands = await engine.rowStands(recorded.uuid).catch(() => undefined)
            if (stands === false) {
              await engine.storeDelete(recordKey(eventId)).catch(() => undefined)
              recorded = undefined
            }
          }
          written =
            recorded ??
            standingWrite(eventId) ??
            (await writeMessage(engine, { ...args, eventId }, session))
          if (recorded === undefined && written.deny === undefined && written.waits !== true) {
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
    const withdrawn = new Set<string>()
    for (const entry of watched) {
      const [, row] = entry
      if (row.turnId !== turnId || row.message.kind !== "person") continue
      rows.push(entry)
      withdrawn.add(row.message.messageId)
    }
    for (const id of armed.waiting) withdrawn.add(id)
    const prompts = [...turnPrompts].filter((prompt) => prompt.turnId === turnId)
    if (rows.length === 0 && prompts.length === 0) {
      return { token: armed.token, withdrawn: [...withdrawn] }
    }

    const note = Promise.withResolvers<void>()
    noting = note
    const them = rows.length === 1 ? "it" : "them"
    const quoted = rows.map(([, row]) => {
      const time = new Date(row.arrival.at).toISOString().slice(11, 19)
      const excerpt = row.message.text.trim().split(/\s+/u).slice(0, 12).join(" ")
      return `${time}Z ${JSON.stringify(excerpt)}`
    })
    let dropped: readonly TurnPrompt[] = []
    const finished = (): ModWithdrawal => {
      for (const prompt of dropped) {
        withdrawn.add(prompt.message.messageId)
        void endPrompt(engine, prompt)
      }
      return { token: armed.token, withdrawn: [...withdrawn] }
    }
    const failed = (error: string): ModWithdrawal => {
      for (const prompt of dropped) {
        leaveStop(prompt)
        void keepDropped(engine, prompt)
      }
      return { token: armed.token, withdrawn: [], error }
    }
    try {
      dropped = await droppedPrompts(prompts, armed.deadline)
      if (rows.length === 0) return finished()
      const text = `The person withdrew ${rows.length} ${rows.length === 1 ? "message" : "messages"} before you acted on ${them}: ${quoted.join("; ")}. Do not act on ${them} unless the person sends ${them} again.`
      const answer = await engine.append({
        message: { type: "user", content: [{ type: "text", text }] },
      })
      if (answer.deny !== undefined) return failed(answer.deny)
      for (const [uuid] of rows) watched.delete(uuid)
      return finished()
    } catch {
      return failed("Claude Code did not append the withdrawal note")
    } finally {
      noting = undefined
      note.resolve()
    }
  }

  const keepOrHold = async (turnId: string, engine: WriterHost | undefined): Promise<void> => {
    for (const [uuid, row] of [...watched]) {
      if (row.turnId !== turnId) continue
      if (!row.isHeld) {
        const stands = await engine?.rowStands(uuid)
        if (watched.get(uuid) !== row) continue
        if (stands ?? (responded || row.isStored)) {
          row.isStored = true
          settleRows([row])
          continue
        }
        row.isHeld = true
      }
      delete row.turnId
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
    interrupted = reason === "aborted"
    settlePrompts((of) => of === turnId)
    const leaveTurn = (): Promise<void> => {
      if (reason === "aborted") {
        writingHeld = writingHeld.then(() => keepOrHold(turnId, engine))
      }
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
    writeMessage,
    writeOnce,
    turnStarted: (turnId: string): void => {
      turn = turnId
      interrupted = false
      responded = false
      requested = false
      prompting = false
      promptEpoch += 1
      for (const row of watched.values()) {
        row.turnId ??= turnId
        row.missesRequest = false
      }
      for (const prompt of storedPrompts.values()) prompt.turnId ??= turnId
      for (const prompt of turnPrompts) prompt.turnId ??= turnId
    },
    turnEnded,
    pointAtTurnEnd: (turnId): void => {
      if (![...turnPrompts].some(({ dropped }) => !dropped)) {
        pointAtUnread((_, row) => row.turnId === turnId)
        return
      }
      for (const row of watched.values()) if (row.turnId === turnId) delete row.turnId
    },
    stepRequested: (): void => {
      requested = true
      settlePrompts(() => true)
      const read = [...watched].filter(([, row]) => {
        if (row.isHeld || (row.turnId !== turn && row.turnId !== undefined)) return false
        const misses = row.missesRequest === true
        row.missesRequest = false
        return !misses
      })
      for (const [uuid] of read) watched.delete(uuid)
      settleRows(read.map(([, row]) => row))
      void writeHeldRows()
    },
    responded: (): void => {
      responded = true
    },
    promptEnters: writeHeldRows,
    sessionEnded: (): void => {
      sessionsEnded += 1
      watched.clear()
      turnPrompts.clear()
      storedPrompts.clear()
      enteredEvents.clear()
      for (const waiting of awaitedRows) waiting.isForeign = true
    },
    claimRow(content, uuid) {
      const claimed = claimAwaited(content, false)
      if (claimed?.eventId !== undefined) enteredEvents.delete(claimed.eventId)
      if (claimed?.stamp.dispatchMessageId !== undefined) {
        storedPrompts.set(uuid, {
          ...(turn === undefined ? {} : { turnId: turn }),
          ...(claimed.eventId === undefined ? {} : { eventId: claimed.eventId }),
        })
      }
      return claimed?.stamp
    },
    appends: (content) => [...appendedRows].some(({ text }) => text === contentText(content)),
    claimForeignRow: (content) => claimAwaited(content, true) !== undefined,
    turn: () => turn,
    idle: () =>
      turn === undefined &&
      !prompting &&
      noting === undefined &&
      [...turnPrompts].every(({ dropped }) => dropped),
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

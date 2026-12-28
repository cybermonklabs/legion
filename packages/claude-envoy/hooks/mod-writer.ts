import type {
  PromptSubmitArgs,
  PromptSubmitResult,
  SessionAppendArgs,
  SessionAppendResult,
} from "claude-code"
import {
  type ComposerRecovery,
  HOST_STOPPED,
  MOD_PLUGIN_NAME,
  type ModAppendOrigin,
  type ModCallArguments,
  type ModCallResults,
  type ModContentBlock,
  type ModEvent,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  type ModTurnReason,
  type ModUnreadMessage,
  type ModWithdrawal,
  unreadRowPrompt,
  WITHDRAWABLE_MESSAGE_LIMIT,
} from "./mod-protocol"

const PROMPT_ROW_MS = 2_000

const TURN_START_MS = 2_000

const CARD_KEY_PREFIX = "message:"

const EVENT_MARK = /^envoy:\n {2}mark: (\S+)/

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
  readonly writeKey?: string
}

interface AwaitedRow {
  readonly text: string
  readonly claim: RowClaim
}

type MessageResult = ModCallResults["session.message"]

interface UnwrittenMessage {
  readonly messageId: string
  readonly withdrawn: PromiseWithResolvers<MessageResult>
  isWithdrawn: boolean
}

const WITHDRAWN: MessageResult = {
  as: "row",
  deny: "the message was not written yet",
  withdrawn: true,
}

function rowText(content: readonly ModContentBlock[]): string {
  return content.map((block) => (typeof block["text"] === "string" ? block["text"] : "")).join("\n")
}

export interface MessageWriterOptions {
  readonly engine: () => WriterHost | undefined
  readonly send: (event: ModEvent) => void
  readonly sleep: (ms: number) => Promise<void>
  readonly sessionId: () => string | undefined
  readonly attribute: (row: ModRowAttribution) => Promise<ModRowAttributionAnswer>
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
  ) => RowClaim | undefined
  readonly turn: () => string | undefined
  readonly idle: () => boolean
  readonly unread: () => string[]
  readonly personAppend: () => Promise<void> | undefined
  readonly withdraw: (args: ModCallArguments["session.withdraw"]) => boolean
  readonly cancelWithdrawal: (token: string) => Promise<ModCallResults["session.withdraw-cancel"]>
  readonly notePending: () => Promise<void> | undefined
  readonly recordedRow: (engine: WriterHost, eventId: string) => Promise<string | undefined>
  readonly rememberPrompt: (
    prompt: Pick<Extract<ComposerRecovery, { kind: "prompt" }>, "eventId" | "messageId">,
  ) => void
  readonly rowRefused: (claim: RowClaim) => void
  readonly conversationEnded: () => void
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
  let written = new Map<string, ModCallResults["session.message"]>()
  const refusedEarly = new Set<string>()
  let appending: Promise<void> = Promise.resolve()
  let attributing: Promise<void> = Promise.resolve()
  let personAppending: Promise<void> | undefined
  const unwritten = new Set<UnwrittenMessage>()

  const rememberWritten = (key: string, result: ModCallResults["session.message"]): void => {
    written.set(key, result)
    const oldest = written.keys().next().value
    if (written.size > WRITTEN_MAX && oldest !== undefined) written.delete(oldest)
  }

  const recordKey = (eventId: string): string =>
    `${CARD_KEY_PREFIX}${options.sessionId() ?? ""}:${eventId}`

  const writeKey = (eventId: string, ...name: readonly string[]): string =>
    JSON.stringify([options.sessionId(), eventId, ...name])

  const writeKeyOf = (
    eventId: string,
    message: ModCallArguments["session.message"]["message"],
  ): string => {
    if (message.kind === "person") return writeKey(eventId, "message", message.messageId)
    if (message.kind === "card" && message.dispatchMessageId !== undefined) {
      return writeKey(eventId, "message", message.dispatchMessageId)
    }
    const mark = EVENT_MARK.exec(message.text)?.[1]
    if (mark !== undefined) return writeKey(eventId, "mark", mark)
    const ofEvent = writeKey(eventId, "message").slice(0, -1)
    const held = [...writing.keys(), ...written.keys()].find((key) => key.startsWith(ofEvent))
    return held ?? writeKey(eventId, "text", message.text)
  }

  const awaitRow = (text: string, claim: RowClaim): { readonly drop: () => void } => {
    const waiting: AwaitedRow = { text, claim }
    awaitedRows.push(waiting)
    const drop = (): void => {
      const at = awaitedRows.indexOf(waiting)
      if (at !== -1) awaitedRows.splice(at, 1)
    }
    return { drop }
  }

  const claimRow: MessageWriter["claimRow"] = (content, origin) => {
    if (origin.kind !== "plugin" || origin.name !== MOD_PLUGIN_NAME) return undefined
    const text = rowText(content)
    const at = awaitedRows.findIndex((waiting) => text.includes(waiting.text))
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
    const row = awaitRow(text, claim)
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
    stillWanted: () => boolean = () => true,
  ): Promise<SessionAppendResult | undefined> => {
    const run = appending.then(async () =>
      stillWanted() ? await engine.append({ message: { type: "user", content } }) : undefined,
    )
    appending = run.then(
      () => undefined,
      () => undefined,
    )
    return run
  }

  const writeAttributed = (
    token: string,
    person: UnwrittenMessage,
    write: (named: (uuid: string) => Promise<unknown>) => Promise<MessageResult>,
  ): Promise<MessageResult> => {
    const note = { token, door: "note" } as const
    const run = attributing.then(async (): Promise<MessageResult> => {
      if (person.isWithdrawn) return WITHDRAWN
      const { saved } = await options.attribute({ ...note, phase: "before-write" })
      if (!saved) {
        return { as: "row", deny: "the record of this Dispatch message could not be saved" }
      }
      return await write((uuid) => options.attribute({ ...note, phase: "after-write", uuid }))
    })
    attributing = run.then(
      () => undefined,
      () => undefined,
    )
    return run
  }

  const deliver = async (
    engine: WriterHost,
    args: ModCallArguments["session.message"],
    person: UnwrittenMessage | undefined,
    key: string | undefined,
  ): Promise<MessageResult> => {
    const note = noting
    if (note !== undefined) await note.promise
    if (person !== undefined && pointing !== undefined) await pointing
    if (person?.isWithdrawn === true) return WITHDRAWN
    if (person !== undefined && unread().length >= WITHDRAWABLE_MESSAGE_LIMIT) {
      return {
        as: "prompt",
        deny: `This session already holds ${WITHDRAWABLE_MESSAGE_LIMIT} queued messages. Send again after the queue has space.`,
      }
    }
    let stoppedCard = false
    const { message, attributionToken: token } = args
    const stamp: RowStamp =
      message.kind === "card" && message.dispatchMessageId !== undefined
        ? { wrote: "message", dispatchMessageId: message.dispatchMessageId }
        : { wrote: "message" }
    if (message.kind !== "status" && turn === undefined && !prompting) {
      if (person !== undefined) unwritten.delete(person)
      const sent = await submitPrompt(engine, message.text, message.kind === "person", {
        stamp,
        ...(token === undefined ? {} : { attributionToken: token }),
        ...(key === undefined ? {} : { writeKey: key }),
      })
      if (sent.drop === undefined) return { as: "prompt" }
      if (sent.drop !== HOST_STOPPED || message.kind === "person") {
        return { deny: sent.drop, as: "prompt" }
      }
      stoppedCard = true
    }
    const write = async (named?: (uuid: string) => Promise<unknown>): Promise<MessageResult> => {
      const answered = Promise.withResolvers<void>()
      const answer = await appendNote(engine, args.content, () => {
        if (person === undefined) return true
        if (person.isWithdrawn) return false
        unwritten.delete(person)
        personAppending = answered.promise
        return true
      }).finally(() => {
        answered.resolve()
        if (personAppending === answered.promise) personAppending = undefined
      })
      if (answer === undefined) return WITHDRAWN
      if (answer.deny !== undefined) return { deny: answer.deny, as: "row" }
      const { uuid } = answer
      const at = Date.now()
      if (message.kind !== "status") {
        watched.set(uuid, { message, at, ...(turn === undefined ? {} : { turnId: turn }) })
        if (turn === undefined && !prompting && !stoppedCard) pointAtUnread((each) => each === uuid)
      }
      await named?.(uuid)
      send({
        kind: "append",
        at,
        uuid,
        door: "note",
        origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
        message: answer.message,
        ...stamp,
      })
      return { uuid, as: "row" }
    }
    return person === undefined || token === undefined
      ? await write()
      : await writeAttributed(token, person, write)
  }

  const writeUnder = async (
    engine: WriterHost,
    args: ModCallArguments["session.message"],
    key: string | undefined,
  ): Promise<ModCallResults["session.message"]> => {
    if (args.message.kind !== "person") return await deliver(engine, args, undefined, key)
    const person: UnwrittenMessage = {
      messageId: args.message.messageId,
      withdrawn: Promise.withResolvers(),
      isWithdrawn: false,
    }
    unwritten.add(person)
    try {
      return await Promise.race([deliver(engine, args, person, key), person.withdrawn.promise])
    } finally {
      unwritten.delete(person)
    }
  }

  const writeOnce = (
    engine: WriterHost,
    eventId: string,
    args: ModCallArguments["session.message"],
  ): Promise<ModCallResults["session.message"]> => {
    const key = writeKeyOf(eventId, args.message)
    const behind = writing.get(key)
    const ofConversation = written
    const run = (async () => {
      await behind?.catch(() => undefined)
      const earlier = written.get(key)
      if (earlier !== undefined) return earlier
      refusedEarly.delete(key)
      const result = await writeUnder(engine, args, key)
      if (result.deny === undefined && !refusedEarly.delete(key) && written === ofConversation) {
        rememberWritten(key, result)
      }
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
    for (const person of unwritten) {
      person.isWithdrawn = true
      person.withdrawn.resolve(WITHDRAWN)
      withdrawn.add(person.messageId)
    }
    unwritten.clear()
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
      if (answer?.deny !== undefined)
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
    writeMessage: (engine, args) => writeUnder(engine, args, undefined),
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
    notePending: () => noting?.promise,
    pointerPending: () => pointing,
    async recordedRow(engine, eventId) {
      const recorded: unknown = await engine.storeGet(recordKey(eventId))
      if (typeof recorded !== "object" || recorded === null) return undefined
      if (!("as" in recorded) || recorded.as !== "row" || !("uuid" in recorded)) return undefined
      return typeof recorded.uuid === "string" ? recorded.uuid : undefined
    },
    rememberPrompt: ({ eventId, messageId }) => {
      if (eventId === undefined) return
      rememberWritten(writeKey(eventId, "message", messageId), { as: "prompt" })
    },
    rowRefused({ writeKey: key }) {
      if (key !== undefined && !written.delete(key)) refusedEarly.add(key)
    },
    conversationEnded() {
      written = new Map()
      refusedEarly.clear()
    },
  }
}

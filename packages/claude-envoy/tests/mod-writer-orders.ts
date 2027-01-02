import type { PromptSubmitArgs, PromptSubmitResult, SessionAppendResult } from "claude-code"
import {
  HOST_STOPPED,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallResults,
  type ModContentBlock,
  type ModEvent,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  type ModTurnReason,
  type ModUnreadMessage,
  modVersionAtLeast,
  personRow,
} from "../hooks/mod-protocol"
import type {
  MessageWriter,
  MessageWriterOptions,
  RecordedWrite,
  RowPlace,
  WriterHost,
} from "../hooks/mod-writer"

export type StartWriter = (options: MessageWriterOptions) => MessageWriter

export type MessageKind = "card" | "direct message as a card" | "person's message"

export type HostEvent =
  | "a message comes"
  | "a write is refused"
  | "a write is answered as its turn ends"
  | "a person presses Enter"
  | "a turn begins"
  | "a quote is dropped"
  | "a quote starts no turn"
  | "the next request is composed"
  | "a step begins"
  | "its request leaves"
  | "0.25 seconds pass"
  | "the model answers"
  | "the step ends before its request"
  | "the request fails"
  | "the turn fails"
  | "a lookup fails"
  | "the turn ends"
  | "an Escape"
  | "a Stop"
  | "a Stop that Claude Code answers late"
  | "a /clear"
  | "a /resume"
  | "a /resume back"
  | "the plugin's server dies"
  | "a new server comes"
  | "the new server sends again"
  | "a question waits"
  | "the server answers"
  | "a write waits"
  | "Claude Code answers the write"
  | "another plugin refuses a person's messages"
  | "the other plugin lets them in"

export interface KnownFault {
  readonly name: string
  readonly says: string
  readonly needs: readonly (readonly HostEvent[])[]
}

export interface Start {
  readonly name: string
  readonly version: string
  readonly hasRecords: boolean
  readonly namesHeldRows?: true
  readonly changesServer?: true
  readonly answersFirst?: true
  readonly refusesPeople?: true
  readonly mail: readonly MessageKind[]
  readonly before: readonly HostEvent[]
  readonly leftOut?: readonly KnownFault[]
}

const ALL_FAIL = "each turn fails before its request until none starts"
export const ENDS = ["the process goes on", "the process is killed", ALL_FAIL] as const
export type End = (typeof ENDS)[number]

const OWN_SESSION = "own"
const STOP_NOTE = "The person withdrew "
const REPLACED = "the plugin took a message's words out of this line"
const ROUNDS_MAX = 20
const SUBMITS_MAX = 3
const ONLY_FLAGS: ReadonlySet<HostEvent> = new Set([
  "a write is refused",
  "a write is answered as its turn ends",
  "a lookup fails",
  "a question waits",
  "a write waits",
])
const LONGEST_SLEEP_MS = 2_000

interface Message {
  readonly id: string
  readonly kind: MessageKind
  readonly words: string
  state: "to write" | "open" | "done" | "told"
  token?: string
  row?: string
  comesAgain: boolean
  isOwed: boolean
  isAhead?: "until its turn ends" | "until the next request"
  lastRow?: Row
}

interface Offer {
  readonly message: Message
  readonly server: number
  readonly switches: number
  readonly isCopy: boolean
  isAsked: boolean
  isAnswered: boolean
  submits: number
}

interface Row {
  readonly uuid: string
  readonly text: string
  readonly message?: Message
  waits: boolean
  place: number
  behind: readonly (QueuedPrompt | Row)[]
  readonly isBehindEnter: boolean
  isCarried: boolean
  isMissed: boolean
  isCutNext: boolean
}

type RowEnd = "rows-given-back" | "rows-let-go" | "rows-read"

interface QueuedPrompt {
  readonly text: string
  readonly answer: (result: PromptSubmitResult) => void
  entersTurn: boolean
}

interface Turn {
  readonly id: string
  readonly typed: Row | undefined
  readonly firstRequest: Row[]
  composed?: readonly Row[]
  isFirst: boolean
  isAnswered: boolean
}

interface Step {
  readonly rows: readonly Row[]
  readonly read: () => void
  isSent: boolean
  isQuiet: boolean
}

const settled = () => new Promise<void>((resolve) => setImmediate(resolve))
const never = <Answer>() => Promise.withResolvers<Answer>().promise

const textOf = (content: readonly ModContentBlock[]): string =>
  content.map((block) => String(block["text"])).join("\n")

export function createWorld(
  {
    version,
    hasRecords,
    mail,
    namesHeldRows,
    changesServer,
    answersFirst,
    refusesPeople: mayRefusePeople,
  }: Start,
  startWriter: StartWriter,
) {
  const faults: string[] = []
  const toCome = [...mail]
  const messages: Message[] = []
  const offers = new Map<string, Offer>()
  const conversations = new Map<string, Row[]>()
  const store = new Map<string, unknown>()
  let session = OWN_SESSION
  let processes = 0
  let made = 0
  let queue: QueuedPrompt[] = []
  let sleepers: (() => void)[] = []
  let turn: Turn | undefined
  let step: Step | undefined
  let entered: Row | undefined
  let isEntering = false
  let places = 0
  let isStopped = false
  let isRefusing = false
  let refusals = 0
  let isAnsweredLate = false
  let lateAnswers: (() => void)[] = []
  let lates = 0
  let endingQuotes: number | undefined
  let isLosing = false
  let losses = 0
  let lostQuotes = 0
  let switches = 0
  let server = 1
  let isServerGone = false
  let unheard: (() => void)[] = []
  let refusesPeople = false
  let peopleRefusals = 0
  let stopping: string | undefined
  let holdsQuestion = false
  let heldQuestions = 0
  let questions: (() => void)[] = []
  let holdsWrite = false
  let heldWrites = 0
  let writes: (() => void)[] = []
  let isNoteOut = false
  const waitingActs = new Set<Promise<void>>()
  const refusedByNew: Message[] = []
  const forgotten = new Set<Message>()
  const notedAnew = new Set<string>()
  const refusedByStore = new Set<Message>()
  const unnamed = new Set<string>()
  const letGo = new Set<string>()
  const leftRows = new Set<string>()

  const fault = (text: string): void => void faults.push(text)
  const rows = (): Row[] => conversations.get(session) ?? []
  const keepRows = (kept: (row: Row) => boolean): void =>
    void conversations.set(session, rows().filter(kept))
  const named = (uuid: string): Row | undefined =>
    rows().find((row) => row.uuid === uuid && (namesHeldRows === true || !row.waits))
  const holds = (row: Row, { words }: Message): boolean =>
    row.text.includes(words) && !row.text.startsWith(STOP_NOTE)
  const writtenIn = (text: string): Message | undefined =>
    messages.find(({ words }) => text === words || text === personRow(words))

  const losesLookup = (): boolean => {
    const isLost = isLosing
    isLosing = false
    return isLost
  }

  const keepAfterEscape = (): void => {
    if (namesHeldRows !== true) keepRows(({ waits }) => !waits)
  }

  const refuses = (): boolean => {
    const refused = isRefusing
    isRefusing = false
    return refused
  }

  const promptsOut = (): readonly (QueuedPrompt | Row)[] => {
    if (namesHeldRows !== true || isEntering || turn !== undefined) return []
    return entered === undefined ? [...queue] : [...queue, entered]
  }

  const addRow = (text: string, waits = false, uuid = `row-${++made}`): Row => {
    const message = writtenIn(text)
    const behind = waits ? promptsOut() : []
    const row: Row = {
      uuid,
      text,
      waits,
      place: waits ? Number.POSITIVE_INFINITY : ++places,
      behind,
      isBehindEnter: entered !== undefined && behind.includes(entered),
      isCarried: false,
      isMissed: false,
      isCutNext: false,
      ...(message === undefined ? {} : { message }),
    }
    conversations.set(session, [...rows(), row])
    if (message === undefined) return row
    message.lastRow = row
    if (session !== OWN_SESSION) fault(`${message.id} shows in another session`)
    if (message.state === "told") fault(`${message.id} shows after its sender heard of its end`)
    const earlier = rows().find((other) => other !== row && other.message === message)
    if (earlier === undefined) return row
    const lookup = unnamed.has(earlier.uuid) ? ", and a lookup did not name its first row" : ""
    fault(`${message.id} shows twice${lookup}`)
    return row
  }

  const judgeQuotes = (text: string): void => {
    if (!takesTurnPrompts) return
    for (const { id, kind, lastRow, words } of messages) {
      const isQuoted = text !== words && text.includes(words)
      if (kind !== "person's message" || !isQuoted) continue
      if (notedAnew.has(lastRow?.uuid ?? "")) fault(`${id} stands as a row and is quoted`)
    }
  }

  const done = (message: Message): void => {
    if (message.state === "told" || message.state === "done") return
    message.state = "done"
    const { id, lastRow } = message
    if (lastRow?.isCarried === true) return
    if (lastRow?.isMissed === true) message.isAhead = "until its turn ends"
    else if (letGo.has(lastRow?.uuid ?? "")) {
      message.state = "told"
      fault(`${id} is called read, and its row was let go`)
    } else {
      const place = lastRow?.isBehindEnter === true ? ", and its row came behind an Enter" : ""
      fault(`${id} is done before a request had it${place}`)
    }
  }

  const tell = (message: Message, end: "withdrawn" | "not known"): void => {
    if (message.state === "told") return
    message.state = "told"
    if (end === "withdrawn" && message.lastRow?.isCarried === true) {
      fault(`${message.id} is called withdrawn, and a request had it`)
    }
  }

  const answered = (message: Message, result: ModCallResults["session.message"]): void => {
    if (message.state !== "open") return
    if (result.deny !== undefined) {
      if (result.withdrawn === true) tell(message, "withdrawn")
      else message.state = "to write"
      return
    }
    if (result.waits !== true) done(message)
    else if (result.uuid !== undefined) follow(message, result.uuid)
  }

  const endedRows = new Map<string, RowEnd>()

  const isDelivered = ({ isOwed, state }: Message): boolean => state === "open" && !isOwed

  const endRow = (message: Message, end: RowEnd): void => {
    if (end === "rows-read") done(message)
    else if (end === "rows-let-go") tell(message, "not known")
    else message.state = "to write"
  }

  const follow = (message: Message, uuid: string): void => {
    if (message.row !== undefined) return
    message.row = uuid
    const end = endedRows.get(uuid)
    if (end !== undefined) endRow(message, end)
  }

  const followAppended = (text: string, uuid: string): void => {
    const message = writtenIn(text)
    if (message?.kind === "person's message" && isDelivered(message)) follow(message, uuid)
  }

  const observe = (event: ModEvent): void => {
    if (event.kind === "append") followAppended(textOf(event.message.content), event.uuid)
    if (event.kind === "rows-given-back") {
      for (const message of messages) {
        const isOwn = !hasRecords || event.tokens?.includes(message.token ?? "") !== false
        const isGivenBack = event.messageIds.includes(message.id) && isOwn
        if (isGivenBack && isDelivered(message)) message.state = "to write"
      }
    }
    if (
      event.kind !== "rows-given-back" &&
      event.kind !== "rows-let-go" &&
      event.kind !== "rows-read"
    ) {
      return
    }
    for (const uuid of event.uuids) {
      endedRows.set(uuid, event.kind)
      const message = messages.find(({ row }) => row === uuid)
      if (message !== undefined && isDelivered(message)) endRow(message, event.kind)
    }
  }

  const hear = (act: () => void): void => {
    if (isServerGone) unheard.push(act)
    else act()
  }

  const attribute = async (asked: ModRowAttribution): Promise<ModRowAttributionAnswer> => {
    const offer = offers.get(asked.token)
    if (offer === undefined) throw new Error(`no message has the token ${asked.token}`)
    if (isServerGone || holdsQuestion) {
      holdsQuestion = false
      offer.isAsked = true
      await new Promise<void>((resolve) => questions.push(resolve))
      offer.isAsked = false
    }
    const { message } = offer
    if (offer.server !== server) {
      const isOfThisSession = offer.switches === switches
      const isPrompted = isEntering || entered !== undefined
      if (asked.phase === "before-write" && isOfThisSession && !isPrompted) {
        refusedByNew.push(message)
        if (!isQueued(message)) forgotten.add(message)
      }
      return { saved: false }
    }
    if (asked.phase === "after-write") return { saved: true }
    if (message.state === "told") return { saved: false, ended: true }
    if (!refuses()) return { saved: true }
    refusedByStore.add(message)
    message.comesAgain = true
    return { saved: false }
  }

  const isRefused = (text: string): boolean =>
    refusesPeople && writtenIn(text)?.kind === "person's message"

  const isSubmittedOn = ({ id, token = "" }: Message): boolean => {
    const sent = offers.get(token)
    if (sent === undefined) return false
    sent.submits += 1
    if (sent.submits <= SUBMITS_MAX) return false
    fault(`${id} is submitted without end`)
    return true
  }

  const startProcess = (): { readonly writer: MessageWriter; readonly engine: WriterHost } => {
    processes += 1
    const own = processes
    const alive = async <Answer>(act: () => Answer | Promise<Answer>): Promise<Answer> =>
      own === processes ? await act() : await never<Answer>()
    const engine: WriterHost = {
      append: ({ message }) =>
        alive(async (): Promise<SessionAppendResult> => {
          const text = textOf(message.content)
          if (isRefused(text) || refuses()) return { deny: "not now" }
          const isFirst = writtenIn(text)?.lastRow === undefined
          const { message: noted, uuid } = addRow(text, true)
          const isNotedAnew = isFirst && !isEntering && noted !== undefined && forgotten.has(noted)
          if (isNotedAnew) notedAnew.add(uuid)
          if (holdsWrite) {
            holdsWrite = false
            isNoteOut = text.startsWith(STOP_NOTE)
            await new Promise<void>((resolve) => writes.push(resolve))
            isNoteOut = false
          }
          if (isAnsweredLate) {
            isAnsweredLate = false
            await new Promise<void>((resolve) => lateAnswers.push(resolve))
          }
          return { uuid, message: { ...message, isMeta: true, role: "user" } }
        }),
      submit: ({ text, asUser, wait }: PromptSubmitArgs) =>
        alive((): PromptSubmitResult | Promise<PromptSubmitResult> => {
          if (isStopped && asUser !== true) return { drop: HOST_STOPPED }
          if (endingQuotes !== undefined && writtenIn(text) === undefined) {
            endingQuotes += 1
            if (endingQuotes > 1) fault("one turn's end sends two quotes")
          }
          judgeQuotes(text)
          const again = writtenIn(text)
          if (again !== undefined) {
            forgotten.delete(again)
            if (isSubmittedOn(again)) return never()
          }
          if (isRefused(text)) return { drop: "another plugin drops it" }
          const { promise, resolve } = Promise.withResolvers<PromptSubmitResult>()
          queue.push({ text, answer: resolve, entersTurn: wait === false })
          return promise
        }),
      rowStands: (uuid) =>
        alive(() => {
          if (losesLookup()) return undefined
          const isNamed = named(uuid) !== undefined
          if (!isNamed && rows().some((row) => row.uuid === uuid)) unnamed.add(uuid)
          return isNamed
        }),
      placeOf: (uuid, answer) =>
        alive((): RowPlace | undefined => {
          if (losesLookup()) return undefined
          const place = named(uuid)?.place
          if (place === undefined) return "gone"
          const below = rows().find((row) => row.uuid === answer)?.place
          return below !== undefined && place < below ? "above" : "below"
        }),
      storeGet: async (key) => store.get(key),
      storeSet: async (key, value) => void store.set(key, value),
      storeDelete: async (key) => void store.delete(key),
      storeKeys: async () => [...store.keys()],
    }
    const writer = startWriter({
      claudeVersion: () => version,
      engine: () => engine,
      send: (event) => {
        if (own !== processes) return
        if (event.kind === "rows-let-go") for (const uuid of event.uuids) letGo.add(uuid)
        hear(() => observe(event))
      },
      sleep: (ms) =>
        ms > LONGEST_SLEEP_MS ? never() : new Promise((resolve) => sleepers.push(resolve)),
      sessionId: () => session,
      isSessionOver: async (asked) => asked !== session,
      attribute: (asked) => alive(() => attribute(asked)),
    })
    return { writer, engine }
  }
  let { writer, engine } = startProcess()

  const offer = (message: Message, isLookedFor = false): void => {
    const own = processes
    const { id, kind, words: text } = message
    const isPerson = kind === "person's message"
    const unread: ModUnreadMessage = isPerson
      ? { kind: "person", messageId: id, text }
      : { kind: "card", text, ...(kind === "card" ? {} : { dispatchMessageId: id }) }
    message.state = "open"
    message.comesAgain = false
    message.isOwed = false
    const token = `token-${offers.size + 1}`
    const isCopy = [...offers.values()].some((other) => other.message === message)
    const sent: Offer = {
      message,
      server,
      switches,
      isCopy,
      isAnswered: false,
      isAsked: false,
      submits: 0,
    }
    offers.set(token, sent)
    message.token = token
    delete message.row
    forgotten.delete(message)
    void writer
      .writeOnce(engine, id, {
        content: [{ type: "text", text }],
        eventId: id,
        message: unread,
        sessionId: OWN_SESSION,
        ...(hasRecords && kind !== "card" ? { attributionToken: token } : {}),
        ...(hasRecords && !isPerson ? { recordName: id } : {}),
        ...(isLookedFor ? { serverVerifiedAbsent: true as const } : {}),
      })
      .then((result) => {
        sent.isAnswered = true
        if (own !== processes || sent.server !== server || isServerGone) return
        answered(message, result)
      })
  }

  const offerAgain = async (): Promise<void> => {
    if (session !== OWN_SESSION || isServerGone) return
    const offered = messages.filter(
      ({ comesAgain, isOwed, state }) =>
        !isOwed && (state === "to write" || (state === "open" && comesAgain)),
    )
    for (const message of offered) offer(message)
    if (offered.length > 0) await settled()
  }

  const openSession = (next: string): void => {
    session = next
    isStopped = false
    for (const row of rows()) row.isCutNext = false
    if (next !== OWN_SESSION) return
    for (const message of messages) {
      if (message.state !== "to write" && message.state !== "open") continue
      if (rows().some((row) => holds(row, message))) message.state = "done"
      else if (isServerGone) message.isOwed = true
      else if (!message.isOwed) offer(message, true)
    }
  }

  const loseAhead = (): void => {
    for (const message of messages) {
      if (message.isAhead === undefined || message.lastRow?.isCarried === true) continue
      delete message.isAhead
      message.state = hasRecords ? "open" : "told"
    }
  }

  const switchTo = (next: string): void => {
    switches += 1
    writer.sessionEnded()
    hear(() => endedRows.clear())
    for (const { lastRow } of messages) if (lastRow !== undefined) leftRows.add(lastRow.uuid)
    keepRows(({ waits }) => !waits)
    loseAhead()
    openSession(next)
  }

  const takesBack = (prompt: QueuedPrompt): boolean => {
    if (!writer.claimForeignRow([{ type: "text", text: prompt.text }])) return false
    addRow("a message for the session before this one was taken back")
    prompt.answer({ text: prompt.text })
    return true
  }

  const enterPrompt = async (prompt: QueuedPrompt): Promise<Row | undefined> => {
    const { text } = prompt
    const own = processes
    const claim = writer.claimRow([{ type: "text", text }])
    const uuid = `row-${++made}`
    const replaced = (): Row => {
      prompt.answer({ text })
      return addRow(REPLACED, false, uuid)
    }
    if (claim !== undefined && !writer.isNeeded(claim)) {
      writer.rowRefused(claim, "refused")
      return replaced()
    }
    if (answersFirst === true && prompt.entersTurn) {
      prompt.answer({ text })
      await settled()
    }
    const token = claim?.name?.token
    if (claim !== undefined && token !== undefined) {
      const asked = { token, uuid, door: "prompt", submitted: true, phase: "before-next" } as const
      const { saved } = await writer.attributeLine(claim, asked)
      const isForgotten = offers.get(asked.token)?.server !== server
      const isRefusedByStore = [...refusedByStore].some(({ words }) => words === text)
      if (own !== processes) return await never<undefined>()
      if (!saved) {
        const isNoted = offers.get(claim.name?.token ?? "")?.server === server
        if (isForgotten && isNoted && !isRefusedByStore) {
          fault("a line loses its words, and the server sent them")
        }
        writer.rowRefused(claim, "unsaved")
        return replaced()
      }
    } else if (refuses()) {
      if (claim !== undefined) writer.rowRefused(claim, "refused")
      prompt.answer({ drop: "its row was refused" })
      return undefined
    }
    const row = addRow(text, false, uuid)
    if (claim !== undefined) writer.rowStored(claim, uuid)
    hear(() => followAppended(text, uuid))
    prompt.answer({ text })
    return row
  }

  const startTurn = (by: QueuedPrompt | Row, typed?: Row): void => {
    isStopped = false
    const id = `turn-${++made}`
    const firstRequest = rows().filter(({ behind }) => !behind.includes(by))
    for (const row of rows()) row.behind = []
    turn = { id, typed, firstRequest, isFirst: true, isAnswered: false }
    writer.turnStarted(id)
  }

  const endTurn = async (reason: ModTurnReason): Promise<void> => {
    if (turn === undefined) throw new Error("no turn runs")
    const { id } = turn
    turn = undefined
    step = undefined
    for (const row of rows()) if (row.place === Number.POSITIVE_INFINITY) row.place = ++places
    if (reason !== "answer") {
      for (const message of messages) {
        if (message.isAhead !== undefined) message.isAhead = "until the next request"
      }
    }
    for (const prompt of queue) prompt.entersTurn = false
    const own = writer
    endingQuotes = 0
    isAnsweredLate = false
    const ended = own.turnEnded(id, reason)
    const late = lateAnswers.splice(0)
    for (const answer of late) answer()
    void ended.then(async (stop) => {
      if (stopping === id) stopping = undefined
      for (const message of messages) {
        if (stop?.withdrawn.includes(message.id) === true) tell(message, "withdrawn")
      }
      if (late.length > 0) await settled()
      own.pointAtTurnEnd(id)
      endingQuotes = undefined
    })
    await settled()
    if (late.length > 0) await settled()
  }

  const abort = async (): Promise<void> => {
    const typed = turn?.isAnswered === false ? turn.typed : undefined
    keepAfterEscape()
    if (typed !== undefined) {
      for (const row of rows().slice(rows().indexOf(typed) + 1)) row.isCutNext = true
      keepRows((row) => row !== typed)
    }
    await endTurn("aborted")
  }

  const interrupt = async (): Promise<void> => {
    isStopped = true
    for (const { answer } of queue.splice(0)) answer({ drop: "removed from the queue" })
    await settled()
    await abort()
  }

  const tellOpen = (isLeft: (message: Message) => boolean): void => {
    for (const message of messages) {
      if (hasRecords && message.state === "open" && isLeft(message)) tell(message, "not known")
    }
  }

  const isQuote = ({ text }: QueuedPrompt): boolean => writtenIn(text) === undefined

  const isPerson = ({ text }: QueuedPrompt): boolean => writtenIn(text)?.kind === "person's message"

  const loseQuote = (answered: (text: string) => PromptSubmitResult): void => {
    const [lost] = queue.splice(queue.findIndex(isQuote), 1)
    if (lost === undefined) throw new Error("no quote waits")
    lostQuotes += 1
    lost.answer(answered(lost.text))
  }

  const isQueued = (message: Message): boolean =>
    message.kind !== "card" && queue.some(({ text }) => writtenIn(text) === message)

  const compose = async (current: Turn): Promise<readonly Row[]> => {
    const entering = queue.filter(({ entersTurn }) => entersTurn)
    queue = queue.filter(({ entersTurn }) => !entersTurn)
    for (const prompt of entering) {
      if (turn !== current) {
        prompt.answer({ drop: "removed from the queue" })
        continue
      }
      if (takesBack(prompt)) continue
      const row = await enterPrompt(prompt)
      if (row !== undefined && current.isFirst) current.firstRequest.push(row)
    }
    return current.isFirst ? current.firstRequest : rows()
  }

  const sendRequest = (): void => {
    if (turn === undefined || step === undefined || step.isSent) return
    step.isSent = true
    turn.isFirst = false
    for (const row of step.rows) {
      if (row.place === Number.POSITIVE_INFINITY) row.place = ++places
      row.waits = false
      row.isCarried = true
    }
  }

  const acts: Record<HostEvent, () => Promise<void> | void> = {
    "a message comes": () => {
      const kind = toCome.shift()
      if (kind === undefined) throw new Error("no message is to come")
      const id = `${kind} ${messages.length + 1}`
      const message: Message = {
        id,
        kind,
        words: `These are the words of ${id}.`,
        state: "to write",
        comesAgain: false,
        isOwed: false,
      }
      messages.push(message)
      offer(message)
    },
    "a write is refused": () => {
      refusals += 1
      isRefusing = true
    },
    "a write is answered as its turn ends": () => {
      lates += 1
      isAnsweredLate = true
    },
    "a person presses Enter": async () => {
      isStopped = false
      notedAnew.clear()
      isEntering = true
      await writer.promptEnters()
      isEntering = false
      keepRows(({ isCutNext }) => !isCutNext)
      entered = addRow("the words that a person typed")
    },
    "a turn begins": async () => {
      if (entered !== undefined) {
        startTurn(entered, entered)
        entered = undefined
        return
      }
      const prompt = queue.shift()
      if (prompt === undefined) throw new Error("no prompt waits")
      keepRows(({ isCutNext }) => !isCutNext)
      if (takesBack(prompt)) {
        startTurn(prompt)
        writer.abortsTurn()
        await abort()
        return
      }
      if ((await enterPrompt(prompt)) !== undefined) startTurn(prompt)
    },
    "a quote is dropped": () => loseQuote(() => ({ drop: "another plugin drops it" })),
    "a quote starts no turn": () => loseQuote((text) => ({ text })),
    "the next request is composed": async () => {
      const current = turn
      if (current === undefined) throw new Error("no turn runs")
      current.composed = await compose(current)
    },
    "a step begins": async () => {
      if (turn === undefined) throw new Error("no turn runs")
      const current = turn
      const composed = current.composed ?? (await compose(current))
      if (turn !== current) return
      delete turn.composed
      for (const row of rows()) row.isMissed = !turn.isFirst && !composed.includes(row)
      step = {
        rows: composed,
        read: writer.stepBegins(),
        isSent: false,
        isQuiet: false,
      }
    },
    "its request leaves": sendRequest,
    "0.25 seconds pass": () => {
      if (step === undefined) throw new Error("no step runs")
      step.isQuiet = true
      step.read()
    },
    "the model answers": () => {
      if (turn === undefined || step === undefined) throw new Error("no step runs")
      sendRequest()
      step.read()
      writer.modelAnswered()
      writer.responded(addRow("the model's answer").uuid)
      turn.isAnswered = true
      step = undefined
    },
    "the step ends before its request": () => {
      step = undefined
    },
    "the request fails": async () => {
      step?.read()
      await endTurn("error")
    },
    "the turn fails": () => endTurn("error"),
    "a lookup fails": () => {
      losses += 1
      isLosing = true
    },
    "the turn ends": () => endTurn("answer"),
    "an Escape": interrupt,
    "a Stop": async () => {
      if (turn === undefined) throw new Error("no turn runs")
      const { id: turnId } = turn
      stopping = turnId
      writer.withdraw({ turnId, token: turnId, deadline: Date.now() + 60_000, waiting: [] })
      tellOpen(({ kind }) => kind === "direct message as a card")
      await interrupt()
    },
    "a Stop that Claude Code answers late": async () => {
      if (turn === undefined) throw new Error("no turn runs")
      const { id: turnId } = turn
      const deadline = Date.now() + LONGEST_SLEEP_MS / 2
      writer.withdraw({ turnId, token: turnId, deadline, waiting: [] })
      tellOpen(({ kind }) => kind === "direct message as a card")
      isStopped = true
      await abort()
      for (const wake of sleepers.splice(0)) wake()
      await settled()
      tellOpen(isQueued)
    },
    "a /clear": () => switchTo("cleared"),
    "a /resume": () => switchTo("resumed"),
    "a /resume back": () => switchTo(OWN_SESSION),
    "the plugin's server dies": () => {
      isServerGone = true
      holdsQuestion = false
      for (const message of messages) {
        message.isOwed ||= message.state === "open" || message.state === "to write"
      }
    },
    "a new server comes": () => {
      isServerGone = false
      server += 1
      endedRows.clear()
      for (const act of unheard.splice(0)) act()
    },
    "the new server sends again": () => {
      for (const message of messages) {
        if (!message.isOwed) continue
        message.isOwed = false
        if (message.state === "open" || message.state === "to write") offer(message)
      }
    },
    "a question waits": () => {
      heldQuestions += 1
      holdsQuestion = true
    },
    "the server answers": () => {
      for (const answer of questions.splice(0)) answer()
    },
    "a write waits": () => {
      heldWrites += 1
      holdsWrite = true
    },
    "Claude Code answers the write": () => {
      for (const answer of writes.splice(0)) answer()
    },
    "another plugin refuses a person's messages": () => {
      peopleRefusals += 1
      refusesPeople = true
      const refused = queue.filter(({ text }) => isRefused(text))
      queue = queue.filter((prompt) => !refused.includes(prompt))
      for (const { answer } of refused) answer({ drop: "another plugin drops it" })
    },
    "the other plugin lets them in": () => {
      refusesPeople = false
    },
  }

  const serverEvents = (): HostEvent[] => {
    if (changesServer !== true) return []
    const events: HostEvent[] = []
    const isOwn = session === OWN_SESSION
    if (isServerGone) events.push("a new server comes")
    else {
      if (server === 1 && messages.length > 0) events.push("the plugin's server dies")
      if (isOwn && messages.some(({ isOwed }) => isOwed)) events.push("the new server sends again")
      if (questions.length > 0) events.push("the server answers")
      else if (heldQuestions === 0 && !holdsQuestion) events.push("a question waits")
    }
    if (writes.length > 0) events.push("Claude Code answers the write")
    else if (heldWrites === 0 && !holdsWrite) events.push("a write waits")
    if (refusesPeople) events.push("the other plugin lets them in")
    else if (mayRefusePeople === true && peopleRefusals === 0 && queue.some(isPerson)) {
      events.push("another plugin refuses a person's messages")
    }
    return events
  }

  const possible = (): HostEvent[] => {
    const events = serverEvents()
    const isOwn = session === OWN_SESSION
    if (waitingActs.size > 0) {
      if (turn !== undefined && !isServerGone) events.push("an Escape", "a Stop")
      return events
    }
    if (toCome.length > 0 && isOwn && !isServerGone) events.push("a message comes")
    if (!isRefusing && refusals === 0) events.push("a write is refused")
    if (turn !== undefined && lates === 0 && toCome.length > 0 && isOwn) {
      events.push("a write is answered as its turn ends")
    }
    const isLookedUp = turn !== undefined || isStopped
    if (losses === 0 && isLookedUp && messages.some(({ state }) => state === "open")) {
      events.push("a lookup fails")
    }
    if (turn === undefined) {
      if (entered !== undefined || queue.length > 0) events.push("a turn begins")
      if (entered !== undefined) return events
      if (lostQuotes < 2 && queue.some(isQuote)) {
        events.push("a quote is dropped", "a quote starts no turn")
      }
      events.push("a person presses Enter")
      if (!isOwn) events.push("a /resume back")
      else if (switches < 2) events.push("a /clear", "a /resume")
      return events
    }
    if (step === undefined) {
      events.push("a step begins", "the turn fails")
      if (turn.isAnswered && turn.composed === undefined) {
        events.push("the turn ends")
        if (namesHeldRows === true && toCome.length > 0 && isOwn) {
          events.push("the next request is composed")
        }
      }
    } else {
      events.push("the model answers")
      if (!step.isSent) events.push("its request leaves", "the step ends before its request")
      else {
        events.push("the request fails")
        if (!step.isQuiet) events.push("0.25 seconds pass")
      }
    }
    events.push("an Escape")
    if (!isServerGone) events.push("a Stop")
    if (isServerGone) return events
    if (hasRecords && messages.some((message) => message.state === "open" && isQueued(message))) {
      events.push("a Stop that Claude Code answers late")
    }
    return events
  }

  const takesTurnPrompts = modVersionAtLeast(version, MOD_TURN_PROMPT_CLAUDE_VERSION)

  const judgeCopies = (): void => {
    if (changesServer !== true || !takesTurnPrompts) return
    if (questions.length === 0 && writes.length === 0) return
    for (const sent of offers.values()) {
      const { isAnswered, isAsked, isCopy, message, server: by } = sent
      if (isAnswered || isAsked || !isCopy || by !== server) continue
      if (message.kind !== "person's message") continue
      const isBehind = [...offers.values()].some(
        (other) => other !== sent && other.message === message && !other.isAnswered,
      )
      if (isBehind || isQueued(message)) continue
      const behind = isNoteOut ? " behind a Stop's note" : ""
      fault(`the copy of ${message.id} waits for its answer${behind}`)
    }
  }

  const judgeRefused = (refused: readonly Message[]): void => {
    if (!takesTurnPrompts || session !== OWN_SESSION) return
    if (isStopped || stopping !== undefined || refusesPeople) return
    for (const message of refused) {
      const { isOwed, kind, state } = message
      if (refusedByStore.has(message)) continue
      if (kind !== "person's message" || state !== "open" || isOwed) continue
      if (isQueued(message) || rows().some((row) => holds(row, message))) continue
      if (writes.length > 0) refusedByNew.push(message)
      else fault(`${message.id} waits, and the new server sent it`)
    }
  }

  const happens = async (event: HostEvent): Promise<void> => {
    if (sleepers.length > 0) {
      for (const wake of sleepers.splice(0)) wake()
      await settled()
    }
    await offerAgain()
    if (!possible().includes(event)) throw new Error(`${event} cannot come now`)
    const act = Promise.resolve(acts[event]())
    let isOver = false
    const over = act.then(() => {
      isOver = true
    })
    await Promise.race([over, settled().then(settled)])
    if (!isOver && (questions.length > 0 || writes.length > 0)) {
      waitingActs.add(over)
      void over.then(() => waitingActs.delete(over))
    } else {
      for (let looks = 0; looks < ROUNDS_MAX && !isOver; looks += 1) {
        for (const wake of sleepers.splice(0)) wake()
        await settled()
      }
      if (!isOver) fault(`${event} waits for good`)
    }
    if (!ONLY_FLAGS.has(event)) await settled()
    judgeCopies()
    judgeRefused(refusedByNew.splice(0))
    refusedByStore.clear()
  }

  const serve = async (): Promise<void> => {
    holdsQuestion = false
    holdsWrite = false
    refusesPeople = false
    if (isServerGone) await happens("a new server comes")
    if (session === OWN_SESSION && messages.some(({ isOwed }) => isOwed)) {
      await happens("the new server sends again")
    }
    while (questions.length > 0 || writes.length > 0) {
      await happens(questions.length > 0 ? "the server answers" : "Claude Code answers the write")
      await settled()
    }
    await Promise.all(waitingActs)
    await settled()
  }

  const runTurn = async (): Promise<void> => {
    if (turn === undefined) return
    if (step === undefined && (!turn.isAnswered || turn.composed !== undefined)) {
      await happens("a step begins")
    }
    if (step !== undefined) await happens("the model answers")
    if (turn !== undefined) await happens("the turn ends")
  }

  const failTurn = async (): Promise<void> => {
    if (turn === undefined) return
    if (step?.isSent === true) {
      await happens("the request fails")
      return
    }
    if (step !== undefined) await happens("the step ends before its request")
    await happens("the turn fails")
  }

  const rest = async (): Promise<void> => {
    while (sleepers.length > 0) {
      for (const wake of sleepers.splice(0)) wake()
      await settled()
    }
  }

  const runQueue = async (run = runTurn): Promise<boolean> => {
    let hasTurns = turn !== undefined
    await run()
    await rest()
    for (let turns = 0; entered !== undefined || queue.length > 0; turns += 1) {
      hasTurns = true
      if (turns === 10) {
        fault("prompts start turns without an end")
        break
      }
      await happens("a turn begins")
      await run()
      await rest()
    }
    return hasTurns
  }

  const typedTurn = async (): Promise<void> => {
    await happens("a person presses Enter")
    await happens("a turn begins")
    for (let steps = 0; steps < 2; steps += 1) {
      await happens("a step begins")
      await happens("the model answers")
    }
    await happens("the turn ends")
    await runQueue()
  }

  const leftByKill = (): string => {
    const kept = (conversations.get(OWN_SESSION) ?? []).filter(({ waits }) => !waits)
    const byPlace = kept.toSorted((one, other) => one.place - other.place)
    return JSON.stringify([
      kept.map((row) => [
        byPlace.indexOf(row),
        row.message?.id,
        row.isCarried,
        messages.filter((message) => holds(row, message)).map(({ id }) => id),
      ]),
      messages.map(({ id, state, comesAgain, isOwed, isAhead, lastRow }) => [
        id,
        state,
        comesAgain,
        isOwed,
        isAhead,
        lastRow && [kept.indexOf(lastRow), lastRow.isCarried, lastRow.isMissed],
      ]),
      Array.from(store, ([key, write]) => [key, (write as RecordedWrite).as]),
    ])
  }

  const kill = (): void => {
    for (const [own, kept] of conversations) {
      conversations.set(
        own,
        kept.filter(({ waits }) => !waits),
      )
    }
    queue = []
    sleepers = []
    turn = undefined
    step = undefined
    entered = undefined
    isRefusing = false
    isAnsweredLate = false
    lateAnswers = []
    endingQuotes = undefined
    isLosing = false
    isServerGone = false
    unheard = []
    refusesPeople = false
    server += 1
    endedRows.clear()
    holdsQuestion = false
    questions = []
    holdsWrite = false
    writes = []
    isNoteOut = false
    waitingActs.clear()
    for (const message of messages) message.isOwed = false
    loseAhead()
    ;({ writer, engine } = startProcess())
    openSession(OWN_SESSION)
  }

  const finish = async (end: End): Promise<{ readonly hadTurns: boolean }> => {
    if (end === "the process is killed") {
      kill()
      await settled()
    }
    await serve()
    const hadTurns = await runQueue(end === ALL_FAIL ? failTurn : runTurn)
    if (session !== OWN_SESSION) await happens("a /resume back")
    await serve()
    for (let offers = 0; offers < 2; offers += 1) {
      await offerAgain()
      await runQueue()
    }
    if (!isStopped) {
      for (const message of messages) {
        const isDue =
          ["open", "to write"].includes(message.state) || message.isAhead === "until its turn ends"
        const isRead = (row: Row): boolean => row.isCarried || row.message === undefined
        if (isDue && !rows().some((row) => holds(row, message) && isRead(row))) {
          fault(`${message.id} waits for a person's prompt in an idle session`)
        }
      }
    }
    await typedTurn()
    await typedTurn()
    for (const message of messages) {
      if (message.state === "told") continue
      if (message.state !== "done") {
        const isLeft = leftRows.has(message.row ?? "")
        const row = isLeft ? ", and its server follows a row from before a switch" : ""
        fault(`${message.id} has no end${row}`)
      }
      if (!rows().some((row) => row.isCarried && holds(row, message))) {
        const row = letGo.has(message.lastRow?.uuid ?? "") ? ", and its row was let go" : ""
        fault(`${message.id} is lost${row}`)
      }
    }
    return { hadTurns }
  }

  return { faults, finish, happens, leftByKill, possible }
}

const comeInOrder = (events: readonly HostEvent[], needs: KnownFault["needs"]): boolean => {
  const [next, ...rest] = needs
  if (next === undefined) return true
  const at = events.findIndex((event) => next.includes(event))
  return at !== -1 && comeInOrder(events.slice(at + 1), rest)
}

export async function searchOrders(
  start: Start,
  depth: number,
  startWriter: StartWriter,
  isSought: (fault: string) => boolean = () => true,
  most = 5,
): Promise<{
  readonly runs: number
  readonly found: readonly string[]
  readonly leftOut: ReadonlySet<KnownFault>
}> {
  let runs = 0
  const found: string[] = []
  const leftOut = new Set<KnownFault>()
  const killed = new Set<string>()
  const firstFault = (
    faults: readonly string[],
    events: readonly HostEvent[],
  ): string | undefined => {
    for (const fault of faults) {
      const known = start.leftOut?.find(
        ({ needs, says }) => fault.endsWith(says) && comeInOrder(events, needs),
      )
      if (known === undefined) return fault
      leftOut.add(known)
    }
    return undefined
  }
  const played = async (events: readonly HostEvent[]) => {
    const world = createWorld(start, startWriter)
    for (const event of events) {
      await world.happens(event)
      if (firstFault(world.faults, events) !== undefined) break
    }
    return world
  }
  const walk = async (events: readonly HostEvent[]): Promise<void> => {
    let next: readonly HostEvent[] = []
    const judged = new Set<End>()
    const all = [...start.before, ...events]
    for (const end of ENDS) {
      runs += 1
      if (judged.has(end)) continue
      const world = await played(all)
      const isEarly = firstFault(world.faults, all) !== undefined
      if (!isEarly) {
        next = world.possible()
        const left = world.leftByKill()
        const { hadTurns } = await world.finish(end)
        if (end === "the process goes on") {
          if (killed.has(left)) judged.add("the process is killed")
          if (!hadTurns) judged.add(ALL_FAIL)
          killed.add(left)
        }
      }
      const first = firstFault(world.faults, all)
      if (first !== undefined && isSought(first)) {
        found.push(`${[...events, ...(isEarly ? [] : [end])].join(", ")}: ${first}`)
      }
      if (isEarly || found.length >= most) return
    }
    if (events.length === depth) return
    for (const event of next) {
      if (found.length >= most) return
      await walk([...events, event])
    }
  }
  await walk([])
  return { runs, found, leftOut }
}

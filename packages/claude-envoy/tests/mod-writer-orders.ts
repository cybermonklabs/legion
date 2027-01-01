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

export interface Start {
  readonly name: string
  readonly version: string
  readonly hasRecords: boolean
  readonly namesHeldRows?: true
  readonly changesServer?: true
  readonly mail: readonly MessageKind[]
  readonly before: readonly HostEvent[]
}

const ALL_FAIL = "each turn fails before its request until none starts"
export const ENDS = ["the process goes on", "the process is killed", ALL_FAIL] as const
export type End = (typeof ENDS)[number]

const OWN_SESSION = "own"
const STOP_NOTE = "The person withdrew "
const REPLACED = "the plugin took a message's words out of this line"
const ROUNDS_MAX = 20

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
  readonly uuids: Set<string>
  state: "to write" | "open" | "done" | "told"
  comesAgain: boolean
  isOwed: boolean
  isAhead?: "until its turn ends" | "until the next request"
  lastRow?: Row
}

interface Offer {
  readonly message: Message
  readonly server: number
  readonly isCopy: boolean
  isAsked: boolean
  isAnswered: boolean
}

interface Row {
  readonly uuid: string
  readonly text: string
  readonly message?: Message
  waits: boolean
  place: number
  behind: readonly (QueuedPrompt | Row)[]
  isCarried: boolean
  isMissed: boolean
  isCutNext: boolean
}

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
  { version, hasRecords, mail, namesHeldRows, changesServer }: Start,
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
  let holdsQuestion = false
  let heldQuestions = 0
  let questions: (() => void)[] = []
  let holdsWrite = false
  let heldWrites = 0
  let writes: (() => void)[] = []
  const waitingActs = new Set<Promise<void>>()
  const refusedByNew: Message[] = []
  const forgotten = new Set<Message>()
  const notedAnew = new Set<string>()
  const refusedByStore = new Set<Message>()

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
    const row: Row = {
      uuid,
      text,
      waits,
      place: waits ? Number.POSITIVE_INFINITY : ++places,
      behind: waits ? promptsOut() : [],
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
    if (rows().filter((other) => other.message === message).length > 1) {
      fault(`${message.id} shows twice`)
    }
    return row
  }

  const judgeQuotes = (text: string): void => {
    if (!takesTurnPrompts) return
    for (const { id, kind, words } of messages) {
      const isQuoted = text !== words && text.includes(words)
      if (kind !== "person's message" || !isQuoted) continue
      if (notedAnew.has(id)) fault(`${id} stands as a row and is quoted`)
    }
  }

  const done = (message: Message): void => {
    if (message.state === "told" || message.state === "done") return
    message.state = "done"
    if (message.lastRow?.isCarried === true) return
    if (message.lastRow?.isMissed === true) message.isAhead = "until its turn ends"
    else fault(`${message.id} is done before a request had it`)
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
    if (result.uuid !== undefined) message.uuids.add(result.uuid)
    if (result.waits !== true) done(message)
  }

  const observe = (event: ModEvent): void => {
    if (event.kind === "append") {
      writtenIn(textOf(event.message.content))?.uuids.add(event.uuid)
      return
    }
    if (event.kind === "rows-given-back") {
      for (const message of messages) {
        const isGivenBack =
          event.messageIds.includes(message.id) ||
          event.uuids.some((uuid) => message.uuids.has(uuid))
        if (isGivenBack && message.state === "open") message.state = "to write"
      }
      return
    }
    if (event.kind !== "rows-read" && event.kind !== "rows-let-go") return
    for (const message of messages) {
      if (!event.uuids.some((uuid) => message.uuids.has(uuid))) continue
      if (event.kind === "rows-read") done(message)
      else tell(message, "not known")
    }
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
      if (asked.phase === "before-write" && entered === undefined) {
        refusedByNew.push(message)
        forgotten.add(message)
      }
      return { saved: false }
    }
    if (asked.phase === "after-write") {
      message.uuids.add(asked.uuid)
      return { saved: true }
    }
    if (message.state === "told") return { saved: false, ended: true }
    if (!refuses()) return { saved: true }
    refusedByStore.add(message)
    message.comesAgain = true
    return { saved: false }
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
          if (refuses()) return { deny: "not now" }
          const { message: noted, uuid } = addRow(text, true)
          if (noted !== undefined && !isEntering && forgotten.has(noted)) notedAnew.add(noted.id)
          if (holdsWrite) {
            holdsWrite = false
            await new Promise<void>((resolve) => writes.push(resolve))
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
          if (again !== undefined) forgotten.delete(again)
          const { promise, resolve } = Promise.withResolvers<PromptSubmitResult>()
          queue.push({ text, answer: resolve, entersTurn: wait === false })
          return promise
        }),
      rowStands: (uuid) =>
        alive(() => {
          if (losesLookup()) return undefined
          return named(uuid) !== undefined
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
        if (own === processes) observe(event)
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
    const sent: Offer = { message, server, isCopy, isAnswered: false, isAsked: false }
    offers.set(token, sent)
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
        if (own === processes && sent.server === server) answered(message, result)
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
    row.message?.uuids.add(uuid)
    if (claim !== undefined) writer.rowStored(claim, uuid)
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
        uuids: new Set(),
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
      if (!isBehind && !isQueued(message)) fault(`the copy of ${message.id} waits for its answer`)
    }
  }

  const judgeRefused = (refused: readonly Message[]): void => {
    if (!takesTurnPrompts || isStopped || session !== OWN_SESSION) return
    for (const message of refused) {
      const { isOwed, kind, state } = message
      if (refusedByStore.has(message)) continue
      if (kind !== "person's message" || state !== "open" || isOwed) continue
      if (isQueued(message) || rows().some((row) => holds(row, message))) continue
      fault(`${message.id} waits, and the new server sent it`)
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
    server += 1
    holdsQuestion = false
    questions = []
    holdsWrite = false
    writes = []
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
      if (message.state !== "done") fault(`${message.id} has no end`)
      if (!rows().some((row) => row.isCarried && holds(row, message))) {
        fault(`${message.id} is lost`)
      }
    }
    return { hadTurns }
  }

  return { faults, finish, happens, leftByKill, possible }
}

export async function searchOrders(
  start: Start,
  depth: number,
  startWriter: StartWriter,
  isSought: (fault: string) => boolean = () => true,
  most = 5,
): Promise<{ readonly runs: number; readonly found: readonly string[] }> {
  let runs = 0
  const found: string[] = []
  const killed = new Set<string>()
  const played = async (events: readonly HostEvent[]) => {
    const world = createWorld(start, startWriter)
    for (const event of [...start.before, ...events]) {
      await world.happens(event)
      if (world.faults.length > 0) break
    }
    return world
  }
  const walk = async (events: readonly HostEvent[]): Promise<void> => {
    let next: readonly HostEvent[] = []
    const judged = new Set<End>()
    for (const end of ENDS) {
      runs += 1
      if (judged.has(end)) continue
      const world = await played(events)
      const isEarly = world.faults.length > 0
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
      const [first] = world.faults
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
  return { runs, found }
}

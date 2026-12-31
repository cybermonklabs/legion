import type { PromptSubmitArgs, PromptSubmitResult, SessionAppendResult } from "claude-code"
import {
  HOST_STOPPED,
  type ModCallResults,
  type ModContentBlock,
  type ModEvent,
  type ModRowAttribution,
  type ModRowAttributionAnswer,
  type ModTurnReason,
  type ModUnreadMessage,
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

export interface Start {
  readonly name: string
  readonly version: string
  readonly hasRecords: boolean
  readonly namesHeldRows?: true
  readonly mail: readonly MessageKind[]
  readonly before: readonly HostEvent[]
}

const ALL_FAIL = "each turn fails before its request until none starts"
export const ENDS = ["the process goes on", "the process is killed", ALL_FAIL] as const
export type End = (typeof ENDS)[number]

const OWN_SESSION = "own"
const STOP_NOTE = "The person withdrew "
const REPLACED = "the plugin took a message's words out of this line"
const ONLY_FLAGS: ReadonlySet<HostEvent> = new Set([
  "a write is refused",
  "a write is answered as its turn ends",
  "a lookup fails",
])
const LONGEST_SLEEP_MS = 2_000

interface Message {
  readonly id: string
  readonly kind: MessageKind
  readonly words: string
  readonly uuids: Set<string>
  state: "to write" | "open" | "done" | "told"
  comesAgain: boolean
  isAhead?: "until its turn ends" | "until the next request"
  lastRow?: Row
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
  { version, hasRecords, mail, namesHeldRows }: Start,
  startWriter: StartWriter,
) {
  const faults: string[] = []
  const toCome = [...mail]
  const messages: Message[] = []
  const messageOf = new Map<string, Message>()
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
    const message = messageOf.get(asked.token)
    if (message === undefined) throw new Error(`no message has the token ${asked.token}`)
    if (asked.phase === "after-write") {
      message.uuids.add(asked.uuid)
      return { saved: true }
    }
    if (message.state === "told") return { saved: false, ended: true }
    if (!refuses()) return { saved: true }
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
          const { uuid } = addRow(text, true)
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
    const token = `token-${messageOf.size + 1}`
    messageOf.set(token, message)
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
        if (own === processes) answered(message, result)
      })
  }

  const offerAgain = async (): Promise<void> => {
    if (session !== OWN_SESSION) return
    const offered = messages.filter(
      ({ comesAgain, state }) => state === "to write" || (state === "open" && comesAgain),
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
      else offer(message, true)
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
      if (!(await attribute(asked)).saved) {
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
      if (turn === undefined) throw new Error("no turn runs")
      turn.composed = await compose(turn)
    },
    "a step begins": async () => {
      if (turn === undefined) throw new Error("no turn runs")
      const composed = turn.composed ?? (await compose(turn))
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
  }

  const possible = (): HostEvent[] => {
    const events: HostEvent[] = []
    const isOwn = session === OWN_SESSION
    if (toCome.length > 0 && isOwn) events.push("a message comes")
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
    events.push("an Escape", "a Stop")
    if (hasRecords && messages.some((message) => message.state === "open" && isQueued(message))) {
      events.push("a Stop that Claude Code answers late")
    }
    return events
  }

  const happens = async (event: HostEvent): Promise<void> => {
    if (sleepers.length > 0) {
      for (const wake of sleepers.splice(0)) wake()
      await settled()
    }
    await offerAgain()
    if (!possible().includes(event)) throw new Error(`${event} cannot come now`)
    await acts[event]()
    if (!ONLY_FLAGS.has(event)) await settled()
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
      messages.map(({ id, state, comesAgain, isAhead, lastRow }) => [
        id,
        state,
        comesAgain,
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
    loseAhead()
    ;({ writer, engine } = startProcess())
    openSession(OWN_SESSION)
  }

  const finish = async (end: End): Promise<{ readonly hadTurns: boolean }> => {
    if (end === "the process is killed") {
      kill()
      await settled()
    }
    const hadTurns = await runQueue(end === ALL_FAIL ? failTurn : runTurn)
    if (session !== OWN_SESSION) await happens("a /resume back")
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

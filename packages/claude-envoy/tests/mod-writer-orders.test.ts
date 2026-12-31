import { expect, test } from "bun:test"
import { MOD_TURN_PROMPT_CLAUDE_VERSION } from "../hooks/mod-protocol"
import {
  createMessageWriter,
  type MessageWriter,
  type MessageWriterOptions,
  type WriterHost,
} from "../hooks/mod-writer"
import { counts, ENDS, type Start, type StartWriter, searchOrders } from "./mod-writer-orders"

const DEPTH = 4
const LAST_BEFORE_TURN_PROMPTS = "2.1.332"

const NEWEST = { version: MOD_TURN_PROMPT_CLAUDE_VERSION, hasRecords: true } as const
const OLDER = { version: LAST_BEFORE_TURN_PROMPTS, hasRecords: true } as const
const WITHOUT_RECORDS = { version: MOD_TURN_PROMPT_CLAUDE_VERSION, hasRecords: false } as const

const IDLE: Start = {
  ...NEWEST,
  name: "an idle session",
  mail: ["person's message", "card"],
  before: [],
}
const BEHIND_ENTER: Start = {
  ...NEWEST,
  name: "a typed turn, two cards after the person's Enter",
  mail: ["card", "card", "person's message"],
  before: ["a person presses Enter", "a message comes", "a message comes", "a turn begins"],
}
const PERSON_BETWEEN: Start = {
  ...BEHIND_ENTER,
  name: "a typed turn, a card and a person's message after the person's Enter",
  mail: ["card", "person's message", "card"],
}
const TYPED: Start = {
  ...NEWEST,
  name: "a typed turn, a direct message before its first step",
  mail: ["direct message as a card", "person's message"],
  before: ["a person presses Enter", "a turn begins", "a message comes"],
}
const BY_DIRECT: Start = {
  ...NEWEST,
  name: "a turn that a direct message started",
  mail: ["direct message as a card", "person's message"],
  before: ["a message comes", "a turn begins"],
}
const BY_PERSON: Start = {
  ...NEWEST,
  name: "a turn that a person's message started",
  mail: ["person's message", "card"],
  before: ["a message comes", "a turn begins"],
}
const TAKEN_BACK: Start = {
  ...BEHIND_ENTER,
  name: "an Escape that takes a requested card back",
  before: [...BEHIND_ENTER.before, "a step begins", "its request leaves", "an Escape"],
}
const WRITTEN_AGAIN: Start = {
  ...BEHIND_ENTER,
  name: "a typed turn whose first step writes such a card again",
  before: [...TAKEN_BACK.before, "a person presses Enter", "a turn begins", "a step begins"],
}
const WITHOUT_RECORD: Start = {
  ...WITHOUT_RECORDS,
  name: "a turn that a card without a record started",
  mail: ["card", "person's message"],
  before: ["a message comes", "a turn begins"],
}

const AFTER_ANSWER: Start = {
  ...NEWEST,
  name: "a typed turn, a card after its first answer",
  mail: ["card", "person's message"],
  before: [
    "a person presses Enter",
    "a turn begins",
    "a step begins",
    "the model answers",
    "a message comes",
  ],
}

const TWO_HELD: Start = {
  ...NEWEST,
  name: "a typed turn, two cards before its first step",
  mail: ["card", "card", "person's message"],
  before: ["a person presses Enter", "a turn begins", "a message comes", "a message comes"],
}

const COMPOSED: Start = {
  ...NEWEST,
  name: "a typed turn, a card after its second request is composed",
  mail: ["card", "card"],
  namesHeldRows: true,
  before: [
    "a person presses Enter",
    "a turn begins",
    "a step begins",
    "the model answers",
    "the next request is composed",
    "a message comes",
  ],
}

const STARTS: readonly Start[] = [
  IDLE,
  BEHIND_ENTER,
  PERSON_BETWEEN,
  TYPED,
  TWO_HELD,
  AFTER_ANSWER,
  BY_DIRECT,
  BY_PERSON,
  TAKEN_BACK,
  WRITTEN_AGAIN,
  {
    ...TYPED,
    ...OLDER,
    name: "a typed turn that takes no prompt, a person's message before its first step",
    mail: ["person's message", "card"],
  },
  WITHOUT_RECORD,
  {
    ...TYPED,
    ...WITHOUT_RECORDS,
    name: "a typed turn, a card without a record before its first step",
    mail: ["card", "person's message"],
  },
]

const HELD_ROWS_NAMED = ", where Claude Code names a row that it still holds"

const inBothWorlds = (start: Start): readonly Start[] => [
  start,
  { ...start, name: `${start.name}${HELD_ROWS_NAMED}`, namesHeldRows: true },
]

const SEARCHED: readonly Start[] = [
  ...STARTS.flatMap(inBothWorlds),
  COMPOSED,
  { ...COMPOSED, ...WITHOUT_RECORDS, name: `${COMPOSED.name}, without records` },
]

test.each(SEARCHED.map((start) => [start.name, start] as const))(
  `every order of up to ${DEPTH} events after %s`,
  async (_, start) => {
    counts.plays = 0
    const { runs, found } = await searchOrders(start, DEPTH, createMessageWriter)
    console.log(`COUNT ${start.name}: ${runs} ends judged, ${counts.plays} played`)
    expect(found).toEqual([])
    expect(runs).toBeGreaterThan(100)
  },
)

const WITHOUT_A_REQUEST: Start = {
  ...NEWEST,
  name: "a typed turn, a card before its first step",
  mail: ["card", "card"],
  before: ["a person presses Enter", "a turn begins", "a message comes"],
}

const FOUND: readonly (readonly [string, Start, Start["before"]])[] = [
  [
    "each message starts at most one more turn over a /clear and a /resume back",
    PERSON_BETWEEN,
    ["the turn fails", "a message comes", "a /clear", "a /resume back"],
  ],
  [
    "each message starts at most one more turn over a /resume and a /resume back",
    PERSON_BETWEEN,
    ["the turn fails", "a message comes", "a /resume", "a /resume back"],
  ],
  [
    "a person's message whose row is refused comes again where only another message's turn ran",
    IDLE,
    ["a message comes", "a message comes", "a write is refused"],
  ],
  [
    "a held card whose row is refused comes again where another prompt still waits",
    PERSON_BETWEEN,
    [
      "a Stop that Claude Code answers late",
      "a message comes",
      "a turn begins",
      "a write is refused",
    ],
  ],
  [
    "a card behind a quote starts a turn where the quote is refused",
    BY_PERSON,
    ["the turn fails", "a message comes", "a write is refused"],
  ],
  [
    "a card whose quote is dropped, and then starts no turn, is quoted again",
    TYPED,
    ["the turn fails", "a quote is dropped", "a quote starts no turn"],
  ],
  [
    "a card that Claude Code answers as its turn ends is in the one quote of that end",
    WITHOUT_A_REQUEST,
    ["a write is answered as its turn ends", "a message comes", "the turn fails"],
  ],
  [
    "a card that Claude Code answers as an Escape takes its row out is written again",
    WITHOUT_A_REQUEST,
    ["a write is answered as its turn ends", "a message comes", "an Escape"],
  ],
  [
    "a held card that Claude Code answers as its turn ends is written once",
    TAKEN_BACK,
    [
      "a person presses Enter",
      "a turn begins",
      "a write is answered as its turn ends",
      "a step begins",
      "the step ends before its request",
      "the turn fails",
    ],
  ],
  [
    "a card that comes while a quote starts its turn is read only by a request that had it",
    WITHOUT_A_REQUEST,
    [
      "the turn fails",
      "a message comes",
      "a turn begins",
      "a step begins",
      "the model answers",
      "the turn ends",
    ],
  ],
  [
    "a person's message that is written as a turn ends, behind another message's prompt, is read only by a request that had it",
    PERSON_BETWEEN,
    ["a write is answered as its turn ends", "a message comes", "a write is refused"],
  ],
  [
    "a card that is written as a turn ends, behind another message's prompt, is read only by a request that had it",
    PERSON_BETWEEN,
    [
      "a write is refused",
      "a write is answered as its turn ends",
      "a step begins",
      "a message comes",
    ],
  ],
  [
    "a card that is written again as a turn ends, behind another message's prompt, is read only by a request that had it",
    TAKEN_BACK,
    ["a message comes", "a person presses Enter", "a turn begins", "a lookup fails"],
  ],
]

const FOUND_IN_BOTH = FOUND.flatMap(([name, start, events]) =>
  inBothWorlds({ ...start, name, before: [...start.before, ...events] }),
)

test.each(FOUND_IN_BOTH.map((start) => [start.name, start] as const))("%s", async (_, start) => {
  const { found } = await searchOrders(start, 0, createMessageWriter)
  expect(found).toEqual([])
})

test.each(["a /clear", "a /resume"] as const)(
  "a person's message whose old prompt waits over %s and a /resume back has an end",
  async (leaves) => {
    const before: Start["before"] = [
      ...AFTER_ANSWER.before,
      "a message comes",
      "the turn ends",
      leaves,
      "a /resume back",
      "a person presses Enter",
    ]
    const { found } = await searchOrders({ ...AFTER_ANSWER, before }, 0, createMessageWriter)
    expect(found).toEqual([])
  },
)

const onEngine = (
  options: MessageWriterOptions,
  change: (engine: WriterHost, writer: () => MessageWriter) => Partial<WriterHost>,
): MessageWriter => {
  const changed = new Map<WriterHost, WriterHost>()
  const changedOf = (engine: WriterHost): WriterHost => {
    const known = changed.get(engine) ?? { ...engine, ...change(engine, () => writer) }
    changed.set(engine, known)
    return known
  }
  const writer: MessageWriter = createMessageWriter({
    ...options,
    engine: () => {
      const engine = options.engine()
      return engine === undefined ? undefined : changedOf(engine)
    },
  })
  return {
    ...writer,
    writeOnce: (engine, eventId, args) => writer.writeOnce(changedOf(engine), eventId, args),
  }
}

const withRows = (
  options: MessageWriterOptions,
  change: (writer: MessageWriter, eventOf: ReadonlyMap<string, string>) => Partial<MessageWriter>,
): MessageWriter => {
  const writer = createMessageWriter(options)
  const eventOf = new Map<string, string>()
  return {
    ...writer,
    async writeOnce(engine, eventId, args) {
      const result = await writer.writeOnce(engine, eventId, args)
      if (result.uuid !== undefined) eventOf.set(result.uuid, eventId)
      return result
    },
    ...change(writer, eventOf),
  }
}

const EARLY = "is done before a request had it"

const BROKEN: readonly (readonly [string, Start, string, StartWriter])[] = [
  [
    "counts a message as it is written",
    IDLE,
    EARLY,
    (options) => {
      const writer = createMessageWriter(options)
      return {
        ...writer,
        async writeOnce(...args) {
          const result = await writer.writeOnce(...args)
          if (result.deny !== undefined || result.as === "prompt") return result
          return { as: "row", uuid: result.uuid }
        },
      }
    },
  ],
  [
    "counts a message at a step that sends no request",
    BY_DIRECT,
    EARLY,
    (options) => {
      const writer = createMessageWriter(options)
      return {
        ...writer,
        stepBegins: () => {
          const read = writer.stepBegins()
          read()
          return read
        },
      }
    },
  ],
  [
    "counts a message before the answer of the turn that it came in",
    TYPED,
    EARLY,
    (options) => {
      const writer = createMessageWriter(options)
      return {
        ...writer,
        turnStarted: (turnId) => {
          writer.turnStarted(turnId)
          writer.modelAnswered()
        },
      }
    },
  ],
  [
    "takes a step without a request for the turn's first one",
    TYPED,
    EARLY,
    (options) => {
      const writer = createMessageWriter(options)
      let steps = 0
      return {
        ...writer,
        turnStarted: (turnId) => {
          steps = 0
          writer.turnStarted(turnId)
        },
        stepBegins: () => {
          steps += 1
          if (steps === 2) writer.modelAnswered()
          return writer.stepBegins()
        },
      }
    },
  ],
  [
    "does not wait for the answer with a row that it writes again",
    WRITTEN_AGAIN,
    EARLY,
    (options) => {
      const written = new Set<string>()
      return onEngine(options, (engine, writer) => ({
        async append(args) {
          const words = JSON.stringify(args.message.content)
          if (written.has(words) && writer().turn() !== undefined) writer().modelAnswered()
          written.add(words)
          return await engine.append(args)
        },
      }))
    },
  ],
  [
    "counts a card that came between a person's Enter and the turn",
    BEHIND_ENTER,
    "is lost",
    (options) => {
      const writer = createMessageWriter(options)
      let isBelow = false
      return {
        ...writer,
        writeOnce: (...args) => {
          isBelow ||= writer.turn() === undefined && !writer.idle()
          return writer.writeOnce(...args)
        },
        turnStarted: (turnId) => {
          writer.turnStarted(turnId)
          if (isBelow) writer.modelAnswered()
          isBelow = false
        },
      }
    },
  ],
  [
    "calls a message withdrawn that a request may have had",
    BY_PERSON,
    "is called withdrawn, and a request had it",
    (options) => {
      const letGo: string[] = []
      const send: MessageWriterOptions["send"] = (event) => {
        if (event.kind === "rows-let-go") letGo.push(...event.uuids)
        else options.send(event)
      }
      return withRows({ ...options, send }, (writer, eventOf) => ({
        async turnEnded(turnId, reason) {
          const stop = await writer.turnEnded(turnId, reason)
          const withdrawn = letGo.splice(0).flatMap((uuid) => eventOf.get(uuid) ?? [])
          return stop === undefined
            ? undefined
            : { ...stop, withdrawn: [...stop.withdrawn, ...withdrawn] }
        },
      }))
    },
  ],
  [
    "writes a message that a Stop ended",
    TYPED,
    "shows after its sender heard of its end",
    (options) =>
      createMessageWriter({
        ...options,
        async attribute(row) {
          await options.attribute(row)
          return { saved: true }
        },
      }),
  ],
  [
    "does not hear that the session has ended",
    IDLE,
    "shows in another session",
    (options) => ({ ...createMessageWriter(options), sessionEnded: () => undefined }),
  ],
  [
    "joins a message that comes again to its refused write",
    IDLE,
    "waits for a person's prompt in an idle session",
    (options) => {
      const writer = createMessageWriter(options)
      const waiting = new Map<string, ReturnType<MessageWriter["writeOnce"]>>()
      return {
        ...writer,
        writeOnce: (engine, eventId, args) => {
          const result = waiting.get(eventId) ?? writer.writeOnce(engine, eventId, args)
          waiting.set(eventId, result)
          return result
        },
      }
    },
  ],
  [
    "leaves a message whose turn failed before its request",
    BY_DIRECT,
    "waits for a person's prompt in an idle session",
    (options) => ({ ...createMessageWriter(options), pointAtTurnEnd: () => undefined }),
  ],
  [
    "starts another turn after each one that fails before its request",
    BY_PERSON,
    "prompts start turns without an end",
    (options) => {
      let quoting: string | undefined
      let isSent = false
      const writer = onEngine(options, (engine) => ({
        submit(args) {
          if (args.asUser !== true) quoting = args.text
          return engine.submit(args)
        },
      }))
      return {
        ...writer,
        turnStarted(turnId) {
          isSent = false
          writer.turnStarted(turnId)
        },
        stepBegins() {
          const read = writer.stepBegins()
          return () => {
            isSent = true
            read()
          }
        },
        pointAtTurnEnd(turnId) {
          writer.pointAtTurnEnd(turnId)
          if (!isSent && quoting !== undefined) void options.engine()?.submit({ text: quoting })
        },
      }
    },
  ],
  [
    "takes a row for gone where a lookup fails",
    BEHIND_ENTER,
    "shows twice",
    (options) =>
      onEngine(options, (engine) => ({
        rowStands: async (uuid) => (await engine.rowStands(uuid)) ?? false,
      })),
  ],
  [
    "takes each row for gone after an Escape",
    BY_PERSON,
    "shows twice",
    (options) => onEngine(options, () => ({ rowStands: async () => false })),
  ],
  [
    "takes each row for standing after an Escape",
    TYPED,
    EARLY,
    (options) => onEngine(options, () => ({ rowStands: async () => true })),
  ],
  [
    "counts a message at an Escape since its row stands",
    WITHOUT_RECORD,
    EARLY,
    (options) =>
      withRows(options, (writer, eventOf) => ({
        async turnEnded(turnId, reason) {
          const stop = await writer.turnEnded(turnId, reason)
          for (const uuid of eventOf.keys()) {
            if (reason !== "aborted" || (await options.engine()?.rowStands(uuid)) !== true) continue
            options.send({ kind: "rows-read", uuids: [uuid] })
          }
          return stop
        },
      })),
  ],
  [
    "takes a row that Claude Code still holds for one that a request carried",
    { ...BEHIND_ENTER, namesHeldRows: true },
    EARLY,
    (options) =>
      onEngine(options, (engine) => ({
        async placeOf(uuid, answer) {
          const place = await engine.placeOf(uuid, answer)
          return place === "below" ? "above" : place
        },
      })),
  ],
  [
    "takes any row below a card for the answer to it",
    { ...TWO_HELD, namesHeldRows: true },
    EARLY,
    (options) =>
      onEngine(options, (engine) => {
        const rows: string[] = []
        return {
          async append(args) {
            const stored = await engine.append(args)
            if (stored.deny === undefined) rows.push(stored.uuid)
            return stored
          },
          async placeOf(uuid, answer) {
            const places = await Promise.all(
              [answer, ...rows].map((other) => engine.placeOf(uuid, other)),
            )
            return places.includes("above") ? "above" : places[0]
          },
        }
      }),
  ],
  [
    "leaves a card that a step counted, though the request of that step did not have it",
    COMPOSED,
    "waits for a person's prompt in an idle session",
    (options) => onEngine(options, () => ({ placeOf: async () => "above" })),
  ],
  [
    "never says that a message was read",
    BY_DIRECT,
    "has no end",
    (options) =>
      createMessageWriter({
        ...options,
        send: (event) => {
          if (event.kind !== "rows-read") options.send(event)
        },
      }),
  ],
  [
    "writes each row twice",
    TYPED,
    "shows twice",
    (options) =>
      onEngine(options, (engine) => ({
        async append(args) {
          await engine.append(args)
          return await engine.append(args)
        },
      })),
  ],
]

test.each(BROKEN)("the judge finds a writer that %s", async (_, start, says, startWriter) => {
  const { found } = await searchOrders(start, 4, startWriter, (fault) => fault.includes(says), 1)
  expect(found).toEqual([expect.stringContaining(says)])
})

const isCovered = (line: string, kept: readonly string[]): boolean => {
  if (kept.includes(line)) return true
  const at = line.indexOf(": ")
  const events = line.slice(0, at)
  const fault = line.slice(at)
  const end = ENDS.find((each) => events.endsWith(each))
  if (end === undefined) return false
  if (end === "the process is killed") return kept.some((each) => each.endsWith(end + fault))
  return kept.includes(`${events.slice(0, -end.length)}the process goes on${fault}`)
}

test.each(BROKEN)("the shorter search misses no fault of a writer that %s", async (name, start, _, startWriter) => {
  const all = async (isWhole: boolean) => {
    counts.isWhole = isWhole
    counts.plays = 0
    const { found } = await searchOrders(start, 3, startWriter, () => true, Number.POSITIVE_INFINITY)
    counts.isWhole = false
    return { found, plays: counts.plays }
  }
  const whole = await all(true)
  const kept = await all(false)
  console.log(`COUNT ${name}: ${whole.found.length} faults in ${whole.plays} plays, ${kept.found.length} in ${kept.plays}`)
  expect(whole.found.filter((line) => !isCovered(line, kept.found))).toEqual([])
  expect(whole.found.length).toBeGreaterThan(0)
})

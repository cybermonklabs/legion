import { expect, test } from "bun:test"
import { MOD_TURN_PROMPT_CLAUDE_VERSION } from "../hooks/mod-protocol"
import { createMessageWriter } from "../hooks/mod-writer"
import { type Start, type StartWriter, searchOrders } from "./mod-writer-orders"

const DEPTH = 4

const TYPED: Start = {
  version: MOD_TURN_PROMPT_CLAUDE_VERSION,
  hasRecords: true,
  changesServer: true,
  name: "a typed turn, a person's message before its first step",
  mail: ["person's message"],
  before: ["a person presses Enter", "a turn begins", "a message comes"],
}
const IDLE: Start = {
  ...TYPED,
  name: "a person's message in an idle session",
  before: ["a message comes"],
}
const BY_PERSON: Start = {
  ...TYPED,
  name: "a turn that a person's message started",
  mail: ["person's message", "person's message"],
  before: ["a message comes", "a turn begins", "the plugin's server dies"],
}
const TWO: Start = {
  ...TYPED,
  name: "a typed turn whose server died behind two messages",
  mail: ["person's message", "person's message"],
  before: [...TYPED.before, "a message comes", "the plugin's server dies"],
}
const BESIDE_CARD: Start = {
  ...TWO,
  name: "a typed turn whose server died behind a person's message and a card",
  mail: ["person's message", "card"],
}
const LINE_ASKED: Start = {
  ...TYPED,
  name: "a line that entered without a server",
  before: [...TYPED.before, "the plugin's server dies", "a step begins", "a new server comes"],
}
const WRITE_ASKED: Start = {
  ...TYPED,
  name: "a line that the new server did not know",
  before: [...LINE_ASKED.before, "the server answers", "a question waits"],
}
const TURN_OVER: Start = {
  ...TYPED,
  name: "a turn that ended without such a line's message",
  before: [...WRITE_ASKED.before, "the model answers", "the turn ends"],
}

const STARTS: readonly Start[] = [
  IDLE,
  TYPED,
  BY_PERSON,
  TWO,
  BESIDE_CARD,
  LINE_ASKED,
  WRITE_ASKED,
  TURN_OVER,
]

test.each(STARTS.map((start) => [start.name, start] as const))(
  `every order of up to ${DEPTH} events, a new server among them, after %s`,
  async (_, start) => {
    const { runs, found } = await searchOrders(start, DEPTH, createMessageWriter)
    expect(found).toEqual([])
    expect(runs).toBeGreaterThan(1_000)
  },
)

const BROKEN: readonly (readonly [string, Start, string, StartWriter])[] = [
  [
    "gives up where the server does not know the older sending",
    WRITE_ASKED,
    "waits, and the new server sent it",
    (options) =>
      createMessageWriter({
        ...options,
        async attribute(row) {
          const answer = await options.attribute(row)
          if (!answer.saved && row.phase === "before-write") throw new Error("not saved")
          return answer
        },
      }),
  ],
  [
    "writes the newer sending as a row in the older one's place",
    WRITE_ASKED,
    "stands as a row and is quoted",
    (options) => {
      let newest: string | undefined
      const writer = createMessageWriter({
        ...options,
        async attribute(row) {
          const answer = await options.attribute(row)
          if (answer.saved || newest === undefined || newest === row.token) return answer
          return await options.attribute({ ...row, token: newest })
        },
      })
      return {
        ...writer,
        writeOnce: (engine, eventId, args) => {
          newest = args.attributionToken
          return writer.writeOnce(engine, eventId, args)
        },
      }
    },
  ],
  [
    "answers a newer sending only after the older one's question",
    WRITE_ASKED,
    "waits for its answer",
    (options) => {
      let question: Promise<unknown> | undefined
      const writer = createMessageWriter({
        ...options,
        attribute(row) {
          const answer = options.attribute(row)
          question = answer
          return answer
        },
      })
      return {
        ...writer,
        async writeOnce(...args) {
          await question
          return await writer.writeOnce(...args)
        },
      }
    },
  ],
  [
    "lets a line lose the words that the new server sent",
    LINE_ASKED,
    "a line loses its words, and the server sent them",
    (options) => ({
      ...createMessageWriter(options),
      attributeLine: (_, row) => options.attribute(row),
    }),
  ],
]

test.each(BROKEN)("the judge finds a writer that %s", async (_, start, says, startWriter) => {
  const isSought = (fault: string): boolean => fault.includes(says)
  const { found } = await searchOrders(start, DEPTH, startWriter, isSought, 1)
  expect(found).toEqual([expect.stringContaining(says)])
})

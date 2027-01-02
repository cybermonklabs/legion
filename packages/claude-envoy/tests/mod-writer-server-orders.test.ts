import { expect, test } from "bun:test"
import { MOD_TURN_PROMPT_CLAUDE_VERSION } from "../hooks/mod-protocol"
import {
  createMessageWriter,
  type MessageWriter,
  type MessageWriterOptions,
} from "../hooks/mod-writer"
import { type KnownFault, type Start, type StartWriter, searchOrders } from "./mod-writer-orders"

const DEPTH = 3

const LET_GO: KnownFault = {
  name: "a row that a Stop let go, and that the next server hears was read",
  says: ", and its row was let go",
  needs: [["the plugin's server dies"], ["a Stop", "a Stop that Claude Code answers late"]],
}
const BEHIND_A_NOTE: KnownFault = {
  name: "a copy that waits behind a Stop's note, which Claude Code has not answered",
  says: "waits for its answer behind a Stop's note",
  needs: [["a write waits"], ["a Stop"], ["a /clear", "a /resume"], ["a /resume back"]],
}
const OLD_ROW_FOLLOWED: KnownFault = {
  name: "a row whose save is answered only after a /clear or a /resume, and a /resume back",
  says: "has no end, and its server follows a row from before a switch",
  needs: [
    ["a write waits"],
    ["the plugin's server dies"],
    ["a /clear", "a /resume"],
    ["a /resume back"],
  ],
}
const ROW_NOT_NAMED: KnownFault = {
  name: "a second row where Claude Code does not name the first one, which it still holds",
  says: "shows twice, and a lookup did not name its first row",
  needs: [["a question waits"], ["an Escape", "a Stop"]],
}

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
  ...LINE_ASKED,
  name: "a line that the new server did not know",
  before: [...LINE_ASKED.before, "the server answers", "a question waits"],
}
const TURN_OVER: Start = {
  ...WRITE_ASKED,
  name: "a turn that ended without such a line's message",
  before: [...WRITE_ASKED.before, "the model answers", "the turn ends"],
}
const HELD: Start = {
  ...WRITE_ASKED,
  name: "a held message whose write waits for the new server",
  answersFirst: true,
  before: [...WRITE_ASKED.before, "the model answers", "a step begins"],
}
const WRITTEN: Start = {
  ...TYPED,
  name: "a message whose row was written as its server died",
  before: [
    ...TYPED.before,
    "a write is refused",
    "a write waits",
    "a step begins",
    "the plugin's server dies",
    "Claude Code answers the write",
    "a new server comes",
  ],
}
const BEHIND_A_PROMPT: Start = {
  ...TYPED,
  name: "a person's message behind a card's prompt that starts no turn yet",
  refusesPeople: true,
  mail: ["card", "person's message"],
  before: ["a message comes", "a message comes"],
}
const LINE_LEFT: Start = {
  ...TYPED,
  name: "a line that an Escape took out, and whose write waits for the new server",
  before: [
    ...TYPED.before,
    "a step begins",
    "an Escape",
    "a person presses Enter",
    "a turn begins",
    "a question waits",
    "a step begins",
    "the plugin's server dies",
    "a new server comes",
  ],
}

const STARTS: readonly (readonly [
  start: Start,
  depthWhereNamed: number,
  leftOutWhereNamed: readonly KnownFault[],
  leftOut: readonly KnownFault[],
])[] = [
  [IDLE, DEPTH, [], []],
  [TYPED, DEPTH, [], []],
  [BY_PERSON, DEPTH + 1, [LET_GO], [LET_GO]],
  [TWO, DEPTH, [], []],
  [BESIDE_CARD, DEPTH + 1, [], []],
  [LINE_ASKED, DEPTH, [], []],
  [WRITE_ASKED, DEPTH, [], []],
  [TURN_OVER, DEPTH + 1, [], []],
  [HELD, DEPTH + 1, [BEHIND_A_NOTE], [ROW_NOT_NAMED]],
  [WRITTEN, DEPTH + 1, [LET_GO, OLD_ROW_FOLLOWED], [LET_GO, OLD_ROW_FOLLOWED]],
  [BEHIND_A_PROMPT, DEPTH, [], []],
  [LINE_LEFT, DEPTH, [LET_GO], [LET_GO, ROW_NOT_NAMED]],
]

const searched = (
  start: Start,
  depth: number,
  leftOut: readonly KnownFault[],
): readonly [string, Start, number, readonly KnownFault[]] => {
  const names = [start.name, ...leftOut.map(({ name }) => `but for ${name}`)].join(", ")
  const title = `every order of up to ${depth} events, a new server among them, after ${names}`
  return [title, { ...start, leftOut }, depth, leftOut]
}

const SEARCHED = STARTS.flatMap(([start, depthWhereNamed, leftOutWhereNamed, leftOut]) => {
  const name = `${start.name}, where Claude Code names a row that it still holds`
  return [
    searched({ ...start, name, namesHeldRows: true }, depthWhereNamed, leftOutWhereNamed),
    searched(start, DEPTH, leftOut),
  ]
})

test.each(SEARCHED)("%s", async (_, start, depth, known) => {
  const { runs, found, leftOut } = await searchOrders(start, depth, createMessageWriter)
  expect(found).toEqual([])
  expect(new Set(leftOut)).toEqual(new Set(known))
  expect(runs).toBeGreaterThan(300)
})

interface Sendings {
  readonly newest: (token: string) => string
  readonly started: (eventId: string) => Promise<unknown> | undefined
}

const withSendings = (
  options: MessageWriterOptions,
  attribute: (sendings: Sendings) => MessageWriterOptions["attribute"],
  waits: (sendings: Sendings, eventId: string) => Promise<unknown> | undefined = () => undefined,
): MessageWriter => {
  const eventOf = new Map<string, string>()
  const tokenOf = new Map<string, string>()
  const questions = new Map<string, Promise<unknown>>()
  const sendings: Sendings = {
    newest: (token) => tokenOf.get(eventOf.get(token) ?? "") ?? token,
    started: (eventId) => questions.get(eventId),
  }
  const ask = attribute(sendings)
  const writer = createMessageWriter({
    ...options,
    attribute(row) {
      const answer = ask(row)
      const eventId = eventOf.get(row.token)
      if (eventId !== undefined) questions.set(eventId, answer)
      return answer
    },
  })
  return {
    ...writer,
    async writeOnce(engine, eventId, args) {
      const token = args.attributionToken
      await waits(sendings, eventId)
      if (token !== undefined) {
        eventOf.set(token, eventId)
        tokenOf.set(eventId, token)
      }
      return await writer.writeOnce(engine, eventId, args)
    },
  }
}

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
    (options) =>
      withSendings(options, ({ newest }) => async (row) => {
        const answer = await options.attribute(row)
        const token = newest(row.token)
        return answer.saved || token === row.token
          ? answer
          : await options.attribute({ ...row, token })
      }),
  ],
  [
    "answers a newer sending only after the older one's question",
    WRITE_ASKED,
    "waits for its answer",
    (options) =>
      withSendings(
        options,
        () => options.attribute,
        ({ started }, eventId) => started(eventId),
      ),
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
  [
    "submits a refused message again under the same sending",
    BEHIND_A_PROMPT,
    "is submitted without end",
    (options) => {
      const again = new Map<string, () => void>()
      const writer = createMessageWriter({
        ...options,
        send: (event) => {
          if (event.kind !== "rows-given-back") options.send(event)
          else for (const id of event.messageIds) again.get(id)?.()
        },
      })
      return {
        ...writer,
        writeOnce: (engine, eventId, args) => {
          const write = () => writer.writeOnce(engine, eventId, args)
          if (args.message.kind === "person") again.set(args.message.messageId, () => void write())
          return write()
        },
      }
    },
  ],
  [
    "names a message that it wrote again by its newer row",
    LINE_LEFT,
    "has no end",
    (options) => {
      const messageOf = new Map<string, string>()
      const newest = new Map<string, string>()
      const stands = (uuid: string, messageId: string | undefined): void => {
        if (messageId === undefined) return
        messageOf.set(uuid, messageId)
        newest.set(messageId, uuid)
      }
      const writer = createMessageWriter({
        ...options,
        send: (event) => {
          if (event.kind === "append") stands(event.uuid, event.dispatchMessageId)
          if (event.kind !== "rows-read") {
            options.send(event)
            return
          }
          const uuids = event.uuids.map((uuid) => newest.get(messageOf.get(uuid) ?? "") ?? uuid)
          options.send({ ...event, uuids })
        },
      })
      return {
        ...writer,
        rowStored: (claim, uuid) => {
          stands(uuid, claim.stamp.dispatchMessageId)
          writer.rowStored(claim, uuid)
        },
      }
    },
  ],
]

test.each(BROKEN)("the judge finds a writer that %s", async (_, start, says, startWriter) => {
  const { found } = await searchOrders(
    start,
    DEPTH,
    startWriter,
    (fault) => fault.endsWith(says),
    1,
  )
  expect(found).toEqual([expect.stringContaining(says)])
})

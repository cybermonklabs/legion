import { expect, test } from "bun:test"
import { MOD_TURN_PROMPT_CLAUDE_VERSION } from "../hooks/mod-protocol"
import { createMessageWriter } from "../hooks/mod-writer"
import { type Start, searchOrders } from "./mod-writer-orders"

const DEPTH = 4
const LAST_BEFORE_TURN_PROMPTS = "2.1.332"

export const NEWEST = { version: MOD_TURN_PROMPT_CLAUDE_VERSION, hasRecords: true } as const
const OLDER = { version: LAST_BEFORE_TURN_PROMPTS, hasRecords: true } as const
export const WITHOUT_RECORDS = {
  version: MOD_TURN_PROMPT_CLAUDE_VERSION,
  hasRecords: false,
} as const

export const IDLE: Start = {
  ...NEWEST,
  name: "an idle session",
  mail: ["person's message", "card"],
  before: [],
}
export const BEHIND_ENTER: Start = {
  ...NEWEST,
  name: "a typed turn, two cards after the person's Enter",
  mail: ["card", "card", "person's message"],
  before: ["a person presses Enter", "a message comes", "a message comes", "a turn begins"],
}
export const PERSON_BETWEEN: Start = {
  ...BEHIND_ENTER,
  name: "a typed turn, a card and a person's message after the person's Enter",
  mail: ["card", "person's message", "card"],
}
export const TYPED: Start = {
  ...NEWEST,
  name: "a typed turn, a direct message before its first step",
  mail: ["direct message as a card", "person's message"],
  before: ["a person presses Enter", "a turn begins", "a message comes"],
}
export const BY_DIRECT: Start = {
  ...NEWEST,
  name: "a turn that a direct message started",
  mail: ["direct message as a card", "person's message"],
  before: ["a message comes", "a turn begins"],
}
export const BY_PERSON: Start = {
  ...NEWEST,
  name: "a turn that a person's message started",
  mail: ["person's message", "card"],
  before: ["a message comes", "a turn begins"],
}
export const TAKEN_BACK: Start = {
  ...BEHIND_ENTER,
  name: "an Escape that takes a requested card back",
  before: [...BEHIND_ENTER.before, "a step begins", "its request leaves", "an Escape"],
}
export const WRITTEN_AGAIN: Start = {
  ...BEHIND_ENTER,
  name: "a typed turn whose first step writes such a card again",
  before: [...TAKEN_BACK.before, "a person presses Enter", "a turn begins", "a step begins"],
}
export const WITHOUT_RECORD: Start = {
  ...WITHOUT_RECORDS,
  name: "a turn that a card without a record started",
  mail: ["card", "person's message"],
  before: ["a message comes", "a turn begins"],
}

export const AFTER_ANSWER: Start = {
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

export const TWO_HELD: Start = {
  ...NEWEST,
  name: "a typed turn, two cards before its first step",
  mail: ["card", "card", "person's message"],
  before: ["a person presses Enter", "a turn begins", "a message comes", "a message comes"],
}

export const COMPOSED: Start = {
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

export const inBothWorlds = (start: Start): readonly Start[] => [
  start,
  { ...start, name: `${start.name}${HELD_ROWS_NAMED}`, namesHeldRows: true },
]

const SEARCHED: readonly Start[] = [
  ...STARTS.flatMap(inBothWorlds),
  COMPOSED,
  { ...COMPOSED, ...WITHOUT_RECORDS, name: `${COMPOSED.name}, without records` },
]

const PARTS = 2

export function searchesPartOfAllStarts(part: number): void {
  const starts = SEARCHED.filter((_, at) => at % PARTS === part)
  test.each(starts.map((start) => [start.name, start] as const))(
    `every order of up to ${DEPTH} events after %s`,
    async (_, start) => {
      const { runs, found } = await searchOrders(start, DEPTH, createMessageWriter)
      expect(found).toEqual([])
      expect(runs).toBeGreaterThan(100)
    },
  )
}

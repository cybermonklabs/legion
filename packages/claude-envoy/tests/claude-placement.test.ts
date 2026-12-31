import { expect, test } from "bun:test"
import type { StreamInput } from "../src/agent-stream-claude"
import {
  ClaudePlacement,
  type ClaudePlacementOptions,
  type ProjectedRow,
} from "../src/claude-placement"

const AT = Date.parse("2026-12-31T00:00:00.000Z")

test("a row the mod sends again while its transcript line has no place is held once, as its newest copy, in the order it first came", () => {
  const recorded: StreamInput[] = []
  const publisher = {
    backfill: () => undefined,
    record: (_subject: string, message: StreamInput) => {
      recorded.push(message)
      return true
    },
    reposition: () => undefined,
  } as unknown as ClaudePlacementOptions["publisher"]
  const placement = new ClaudePlacement({
    framesSubject: () => "frames",
    noteRow: () => undefined,
    publisher,
    recordedPlace: () => undefined,
  })
  const row = (streamId: string, words: string): ProjectedRow => [
    "frames",
    { content: words, role: "user", streamId, timestamp: AT },
    false,
    undefined,
    "row-1",
    false,
  ]
  placement.publish(row("u:row-1", "copy 0"))
  placement.publish(row("u:card-1", "the card"))
  for (let copy = 1; copy < 1_000; copy += 1) placement.publish(row("u:row-1", `copy ${copy}`))
  placement.place("row-1", AT, true, false)
  expect(recorded.map((message) => ("content" in message ? message.content : undefined))).toEqual([
    "copy 999",
    "the card",
  ])
})

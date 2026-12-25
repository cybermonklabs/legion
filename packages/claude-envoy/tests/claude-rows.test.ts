import { describe, expect, test } from "bun:test"
import midTurnFixture from "../../contracts/fixtures/claude-mid-turn-message.json"
import { claudeMidTurnMessage } from "../src/claude-rows"

describe("claudeMidTurnMessage reads contracts' fixtures/claude-mid-turn-message.json", () => {
  for (const row of midTurnFixture.cases) {
    test(row.name, () => {
      expect(claudeMidTurnMessage(row.text)).toBe(row.words ?? undefined)
    })
  }
})

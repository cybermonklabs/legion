import { describe, expect, test } from "bun:test"
import midTurnFixture from "../../contracts/fixtures/claude-mid-turn-message.json"
import { claudeMidTurnMessage } from "../src/claude-rows"

// The daemon's Claude Code bridge copies this reading by hand into Go (midTurnMessage,
// packages/daemon/internal/claudebridge/native_writes.go), and its
// TestMidTurnMessageReadsTheContractsFixture reads these same rows: a change to the wrapper this
// reads changes the fixture and the Go copy with it. A row whose words are null is no wrapper.
describe("claudeMidTurnMessage reads contracts' fixtures/claude-mid-turn-message.json", () => {
  for (const row of midTurnFixture.cases) {
    test(row.name, () => {
      expect(claudeMidTurnMessage(row.text)).toBe(row.words ?? undefined)
    })
  }
})

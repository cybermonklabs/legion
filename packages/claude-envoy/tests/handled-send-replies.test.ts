import { describe, expect, test } from "bun:test"
import type { MessageRead } from "@legion/contracts"
import { handledAttemptOutcome } from "@legion/pi-shared/accept-user-turn"
import fixture from "../../contracts/fixtures/handled-send-replies.json"
import {
  bridgeWithdrewReply,
  GIVEN_UP_REPLIES,
  NATIVE_WRITE_UNKNOWN_REPLY,
} from "../src/user-turn-router"

// The daemon's Claude Code bridge copies these reply texts and this rule by hand into Go
// (packages/daemon/internal/claudebridge/heldreport.go: cannotTellReply, givenUpReplies,
// withdrawalReply, withdrawn and unreached), and its TestHeldSendRepliesReadTheContractsFixture
// reads the same fixture: a change on either side that the other does not follow is red on the
// side that did not move.
describe("claude-envoy's reply texts read contracts' fixtures/handled-send-replies.json", () => {
  test("the cannot-tell reply, the given-up replies and the withdrawal reply", () => {
    expect(NATIVE_WRITE_UNKNOWN_REPLY).toBe(fixture.replies.native_write_unknown)
    expect(GIVEN_UP_REPLIES).toEqual(fixture.replies.given_up)
    expect(bridgeWithdrewReply(fixture.replies.bridge_withdrew.reason)).toBe(
      fixture.replies.bridge_withdrew.reply,
    )
  })
})

describe("handledAttemptOutcome reads contracts' fixtures/handled-send-replies.json", () => {
  const now = new Date().toISOString()
  for (const row of fixture.cases) {
    test(row.name, () => {
      const thread = {
        message: {
          id: fixture.message,
          author: { kind: "user", id: "person" },
          body: "the person's words",
          created_at: now,
          deliveries: [
            { ...fixture.base_attempt, created_at: now, accepted_at: now, ...row.attempt },
          ],
        },
        replies: row.replies,
      } as unknown as MessageRead
      expect(
        handledAttemptOutcome(thread, { id: fixture.message, attempt: 1 }, fixture.session),
      ).toBe((row.want ?? undefined) as "turn" | "cannot-tell" | undefined)
    })
  }
})

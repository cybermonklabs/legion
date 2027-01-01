import { expect, test } from "bun:test"
import { span } from "@legion/test-fixtures/wait"
import { codexConversations, hookContextRow, inputRows, turnStarted } from "./codex-record-fixture"

const open = codexConversations()

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const SEND = "019c0000-0000-7000-8000-000000000001"

const QUIET_MS = 1_000
const NO_ANSWER_COMES = "an answer that must not come leaves no later fact to wait for"

test.each([false, true])(
  "a direct post corrected after the agent had it shows as a card, managed %s",
  async (managed) => {
    const run = open(THREAD, { managed })
    const journal = run.rollout({ made: 1 })
    if (managed) journal.append(turnStarted)
    const env = managed ? { ...run.managedRole(journal), ...run.nativeQueue() } : {}
    await run.start(journal, { env })
    const first = run.send(run.person(SEND, "Ship it.", { post: true }))
    if (managed) {
      const context = await run.postToolUse(env)
      expect(context).toContain(`(message ${SEND}, attempt 1):\nShip it.`)
      journal.append(hookContextRow(context))
    } else {
      const queued = await run.nextRun()
      queued.end()
      expect(queued.message).toBe("Ship it.")
      journal.append(...inputRows(queued.message, queued.clientId))
    }
    await run.until("the message's answer", () => first.answers().includes("done"))

    const editedAt = "2026-09-30T00:01:00Z"
    const corrected = run.send(run.person(SEND, "Ship it on Friday.", { post: true, editedAt }))
    if (managed) {
      const card = await run.nextNativeRun()
      expect(card.message).toContain("Ship it on Friday.")
      expect(card.message).toContain("envoy:")
      await span(QUIET_MS, NO_ANSWER_COMES)
      expect(corrected.answers()).not.toContain("done")
      journal.append(...inputRows(card.message, card.clientId))
      await run.until("the corrected card's answer", () => corrected.answers().includes("done"))
    } else {
      const card = await run.nextRun()
      card.end()
      expect(card.message).toContain("Ship it on Friday.")
      expect(card.message).not.toBe("Ship it on Friday.")
    }
  },
)

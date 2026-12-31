import { expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { codexConversations, type RelayedFrame } from "./codex-record-fixture"

const openConversation = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const TOPIC = "notifications.dispatch.issue.CORE-2.message"
const EVENT = "dispatch-7"
const ALICE = { kind: "user", id: "alice" }

const removal: RelayedFrame = {
  subject: legacyAgentSubject(THREAD),
  payload: JSON.stringify({
    event_id: EVENT,
    source: "dispatch",
    source_event_id: "7",
    topic: legacyAgentSubject(THREAD),
    dedupe_key: EVENT,
    issued_at: Date.now(),
    payload_summary: "CORE-2 subscription removed",
    trace_id: "trace-7",
    payload: JSON.stringify({
      issue_key: "CORE-2",
      type: "subscription.removed",
      actor: ALICE,
      payload: { session_id: THREAD, by: ALICE, topics: [TOPIC] },
    }),
  }),
}

test.each(["as a message", "in Dispatch's list at the start"] as const)(
  "an unsubscribe that comes %s ends the follow, is reported, and holds after a restart",
  async (how) => {
    const run = openConversation(THREAD, { follows: [TOPIC] })
    const journal = run.rollout({ made: 1 })
    if (how !== "as a message") {
      const requested_at = new Date().toISOString()
      run.unsubscribes.push({ event_id: EVENT, topics: [TOPIC], requested_at })
    }
    await run.start(journal)
    if (how === "as a message") {
      expect(run.registrations.at(-1)?.topics).toContain(TOPIC)
      run.send(removal)
    }
    await run.until("the report", () => run.unsubscribeReports.length > 0)
    expect(run.releases).toContain("POST /v1/interests/unsubscribe")

    await run.kill()
    const before = run.registrations.length
    await run.start(journal)
    await run.until("the next registration", () => run.registrations.length > before)
    expect(run.registrations.at(-1)?.topics).not.toContain(TOPIC)
    expect(new Set(run.unsubscribeReports)).toEqual(new Set([EVENT]))
  },
)

import { expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { codexConversations, type RelayedFrame } from "./codex-record-fixture"

const openConversation = codexConversations()
const ROW_MS = 20_000
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const ISSUE = "notifications.dispatch.issue.CORE-2"
const TOPIC = `${ISSUE}.>`
const FORMS = [ISSUE, TOPIC]
const RELEASE = "POST /v1/interests/unsubscribe"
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

const forms = (topics: readonly string[] = []): readonly string[] =>
  FORMS.filter((topic) => topics.includes(topic))

test.each(["as a message", "in Dispatch's list at the start"] as const)(
  "an unsubscribe that comes %s ends the follow, is reported, and holds after a restart",
  async (how) => {
    useRowGuard(ROW_MS)
    const run = openConversation(THREAD, { follows: FORMS })
    const journal = run.rollout({ made: 1 })
    if (how !== "as a message") {
      const requested_at = new Date().toISOString()
      run.unsubscribes.push({ event_id: EVENT, topics: [TOPIC], requested_at })
    }
    await run.start(journal)
    if (how === "as a message") {
      expect(forms(run.registrations.at(-1)?.topics)).toEqual(FORMS)
      run.send(removal)
    }
    await run.until("the report", () => run.unsubscribeReports.length > 0)
    expect(run.releases).toContain(RELEASE)

    await run.kill()
    const before = run.registrations.length
    await run.start(journal)
    await run.until("the next registration", () => run.registrations.length > before)
    expect(forms(run.registrations.at(-1)?.topics)).toEqual([])
    expect(new Set(run.unsubscribeReports)).toEqual(new Set([EVENT]))
  },
)

async function cutOff() {
  useRowGuard(ROW_MS)
  const run = openConversation(THREAD, { follows: FORMS })
  const journal = run.rollout({ made: 1 })
  run.refuseReleases(true)
  await run.start(journal)
  run.send(removal)
  await run.until("the unsubscribe at the listener", () => run.releases.includes(RELEASE))
  return { run, journal }
}

test("an unsubscribe that a kill cuts off before the listener's answer brings the topic back at no later start", async () => {
  const { run, journal } = await cutOff()
  await run.kill()
  expect(run.unsubscribeReports).toEqual([])

  run.refuseReleases(false)
  for (const start of ["the next start", "the start after it"]) {
    const before = run.registrations.length
    await run.start(journal)
    await run.until("the report", () => run.unsubscribeReports.length > 0)
    await run.until("the registration", () => run.registrations.length > before)
    const since = run.registrations.slice(before)
    expect(forms(since.flatMap(({ topics }) => topics)), start).toEqual([])
    await run.kill()
  }
})

test("an unsubscribe that a kill cuts off leaves a follow made since, also at the listener", async () => {
  const { run, journal } = await cutOff()
  await run.callTool("envoy_subscribe", { topics: [TOPIC] })
  await run.kill()

  run.refuseReleases(false)
  const released = run.releases.length
  const before = run.registrations.length
  await run.start(journal)
  await run.until("the report", () => run.unsubscribeReports.length > 0)
  await run.until("the registration", () => run.registrations.length > before)
  expect(run.releases.slice(released)).not.toContain(RELEASE)
  expect(forms(run.registrations.at(-1)?.topics)).toEqual(FORMS)
})

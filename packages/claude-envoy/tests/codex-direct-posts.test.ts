import { expect, test } from "bun:test"
import { codexConversations, inputRows } from "./codex-record-fixture"

const open = codexConversations()

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const SEND = "019c0000-0000-7000-8000-000000000001"

test("a direct post corrected after the agent had it shows as a card", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const first = run.send(run.person(SEND, "Ship it.", { post: true }))
  const queued = await run.nextRun()
  queued.end()
  expect(queued.message).toBe("Ship it.")
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the message's answer", () => first.isHandled())

  const editedAt = "2026-09-30T00:01:00Z"
  run.send(run.person(SEND, "Ship it on Friday.", { post: true, editedAt }))
  const card = await run.nextRun()
  card.end()
  expect(card.message).toContain("Ship it on Friday.")
  expect(card.message).not.toBe("Ship it on Friday.")
})

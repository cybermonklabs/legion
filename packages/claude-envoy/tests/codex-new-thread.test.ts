import { expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { join } from "node:path"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { codexConversations, toolCallRow, turnStarted } from "./codex-record-fixture"

const openConversation = codexConversations()
const FIRST = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"

test.each([
  ["that no hook took", false],
  ["whose hook ended without its note", true],
] as const)(
  "outside a pod and without a role, a message %s stays with its own session at a /new",
  async (_, isTaken) => {
    const run = openConversation(FIRST)
    const first = run.rollout({ made: 1 })
    first.append(turnStarted, toolCallRow())
    await run.start(first)
    run.send(run.mail("evt-first", "for the first session"))
    run.send(run.person("019c0000-0000-7000-8000-000000000001", "A person, to the first session."))
    await run.until("both messages waiting", () => run.waiting() === 2)
    if (isTaken) {
      expect(await run.postToolUse()).toContain("A person, to the first session.")
      rmSync(join(codexInboxDirectory(run.state, FIRST), "finished"), { recursive: true })
    }

    await run.record(run.rollout({ thread: NEXT, made: 2 }))
    await run.until("the next session to register", run.subscribed)
    run.send(run.mail("evt-next", "for the next session"))
    const queued = await run.nextRun()
    expect(queued.thread).toBe(NEXT)
    expect(queued.message).toContain("for the next session")
    expect(run.queuedRuns()).toBe(1)
  },
)

test("a person's prompt in a thread that Codex still holds gives that session its mail again, and a queued turn there does not", async () => {
  const run = openConversation(FIRST)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const fork = run.rollout({ thread: NEXT, made: 2, base: first.here(), forkedFrom: FIRST })
  await run.record(fork)
  const servesOnly = (one: string, other: string) => () =>
    run.subscribed(one) && !run.subscribed(other)
  await run.until("the fork alone to be registered", servesOnly(NEXT, FIRST))

  expect(await run.prompt(first, "queue")).toBe(NEXT)
  expect(await run.prompt(first, "user")).toBe(FIRST)
  await run.until("the first session alone to be registered", servesOnly(FIRST, NEXT))
  run.send(run.mail("evt-back", "for the session that the person went back to"))
  const queued = await run.nextRun()
  expect(queued.thread).toBe(FIRST)
  expect(queued.message).toContain("for the session that the person went back to")
  expect(run.queuedRuns()).toBe(1)
  queued.end()

  expect(await run.prompt(fork, "user")).toBe(NEXT)
  await run.until("the fork to be registered again", () => run.subscribed(NEXT))
})

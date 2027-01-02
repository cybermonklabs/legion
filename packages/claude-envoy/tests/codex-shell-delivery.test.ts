import { expect, test } from "bun:test"
import { existsSync, mkdirSync, readFileSync, realpathSync } from "node:fs"
import { join } from "node:path"
import { codexConversations } from "./codex-record-fixture"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"

test("a managed Codex worker gets a person's shell line as text in its native queue", async () => {
  const run = open(THREAD, { managed: true })
  const journal = run.rollout({ made: 1 })
  const env = { ...run.managedRole(journal), ...run.nativeQueue() }
  await run.start(journal, { env })
  const marker = join(run.home, "unexpected-shell")
  const body = `!printf x > ${marker}`
  const id = crypto.randomUUID()
  run.send(run.person(id, body, { issuedAt: Date.now() }))
  await run.until(
    "the native queue or a command answer",
    () => run.firstNativeInput() !== undefined || run.dispatch.replies.length > 0,
  )
  const queued = run.firstNativeInput()
  expect(existsSync(marker)).toBe(false)
  expect(run.dispatch.accepts).toEqual([`${id}#1`])
  expect(run.dispatch.replies).toEqual([])
  expect(queued?.thread).toBe(THREAD)
  expect(queued?.message).toBe(body)
})

const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"

test("a resumed Codex thread runs a shell line in its own directory", async () => {
  const run = open(THREAD)
  await run.start(run.rollout({ made: 1 }))
  const beta = join(realpathSync(run.root), "beta")
  mkdirSync(beta)
  await run.record(run.rollout({ thread: NEXT, made: 2 }), false, "resume", beta)
  await run.until(
    "the resumed thread alone to register",
    () => run.subscribed(NEXT) && !run.subscribed(THREAD),
  )
  const id = crypto.randomUUID()
  run.send(run.person(id, "!printf x >> marker && pwd", { issuedAt: Date.now() }))
  await run.until("the shell reply", () => run.dispatch.replies.length > 0)
  const reply = run.dispatch.replies[0]?.body
  expect(String(reply?.["body"]).split("\n")).toContain(beta)
  expect(readFileSync(join(beta, "marker"), "utf8")).toBe("x")
  expect(existsSync(join(run.root, "marker"))).toBe(false)
})

test("a shell line after Codex unloads the thread is refused without running", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await run.unload(THREAD)
  const marker = join(run.home, "ran-after-end")
  const line = `!printf x > ${marker}`
  run.send(run.person(crypto.randomUUID(), line, { issuedAt: Date.now() }))
  await run.until("the refusal", () => run.dispatch.replies.length > 0)
  expect(existsSync(marker)).toBe(false)
  expect(run.dispatch.replies[0]?.body).toMatchObject({ command_outcome: "not_sent" })
  expect(run.dispatch.replies[0]?.body["body"]).toContain("the session is no longer current")
})

test("the next prompt keeps the waiting shell output after leaving and returning to a thread", async () => {
  const run = open(THREAD)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  run.send(run.person(crypto.randomUUID(), "!printf for-the-agent", { issuedAt: Date.now() }))
  await run.until("the shell report in the original inbox", () => run.waiting() === 1)
  const other = run.rollout({ thread: NEXT, made: 2 })
  await run.sessionStart(other)
  await run.until(
    "the next thread alone to register",
    () => run.subscribed(NEXT) && !run.subscribed(THREAD),
  )
  expect(await run.promptContext(other)).not.toContain("for-the-agent")
  await run.sessionStart(first)
  await run.until(
    "the first thread alone to register",
    () => run.subscribed(THREAD) && !run.subscribed(NEXT),
  )
  expect(run.waiting()).toBe(1)
  expect(await run.promptContext(first)).toContain("for-the-agent")
  expect(await run.promptContext(first)).not.toContain("for-the-agent")
  expect(run.waiting()).toBe(0)
})

test("the active Codex thread runs a shell line before the registration reply", async () => {
  const registration = Promise.withResolvers<void>()
  const run = open(THREAD, { registrationReply: registration.promise })
  try {
    await run.start(run.rollout({ made: 1 }))
    const id = crypto.randomUUID()
    run.send(run.person(id, "!printf x >> startup-marker", { issuedAt: Date.now() }))
    await run.until("one reply while registration is open", () => run.dispatch.replies.length > 0)
    expect(run.dispatch.accepts).toEqual([`${id}#1`])
    expect(run.dispatch.replies[0]?.body).toMatchObject({ command_outcome: "ran" })
    expect(readFileSync(join(run.root, "startup-marker"), "utf8")).toBe("x")
  } finally {
    registration.resolve()
  }
})

test("an ended Codex thread stays closed while listener registration is pending", async () => {
  const registration = Promise.withResolvers<void>()
  const run = open(THREAD, { registrationReply: registration.promise })
  try {
    await run.start(run.rollout({ made: 1 }))
    await run.unload(THREAD)
    const marker = join(run.home, "closed-during-registration")
    run.send(run.person(crypto.randomUUID(), `!printf x > ${marker}`, { issuedAt: Date.now() }))
    await run.until("a refusal before registration finishes", () => run.dispatch.replies.length > 0)
    expect(run.dispatch.replies[0]?.body).toMatchObject({ command_outcome: "not_sent" })
    expect(existsSync(marker)).toBe(false)
  } finally {
    registration.resolve()
  }
})

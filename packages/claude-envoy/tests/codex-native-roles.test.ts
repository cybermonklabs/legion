import { expect, test } from "bun:test"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { wordsOf } from "./agent-mail"
import type { NativeSeen } from "./codex-native-entry"
import {
  during,
  LAST,
  type NativeRun,
  NEXT,
  startWithTurn,
  THREAD,
  writeRow,
} from "./codex-native-session"
import {
  codexConversations,
  type QueueRun,
  type Rollout,
  turnEnded,
  turnStartedBy,
} from "./codex-record-fixture"
import { ROLE, THIRD } from "./watched-service"

const open = codexConversations()

const startSession = (options: { readonly roleHolder?: string } = {}) =>
  startWithTurn(open(THREAD, { signsIn: true, ...options }))

const takeRole = (run: NativeRun): Promise<unknown> =>
  during(run, "the claim to be answered", run.callTool("envoy_role_set", { role: ROLE }))

const seen = (run: NativeRun, what: string, isSeen: (now: NativeSeen) => boolean): Promise<true> =>
  run.until(what, async () => isSeen(await run.native.look()))

const asksForToken =
  (session: string) =>
  ({ requests }: NativeSeen): boolean =>
    requests.some((asked) => asked.session === session)

async function beginThread(run: NativeRun, thread: string): Promise<Rollout> {
  const next = run.rollout({ thread, made: thread === NEXT ? 2 : 3 })
  next.append(turnStartedBy("user"), turnEnded)
  await run.record(next)
  return next
}

async function showRoleMail(run: NativeRun, journal: Rollout): Promise<QueueRun> {
  const queued = await during(run, "the role's mail to reach Codex", run.nextRun())
  queued.end()
  writeRow(journal, queued)
  expect(queued.thread).toBe(journal.thread)
  return queued
}

test("a role's mail around a /new shows once, and a session that keeps asking never gets the role", async () => {
  const { run, journal } = await startSession()
  await takeRole(run)
  await run.native.call("thirdAsks")
  await run.native.call("loseReceipt")
  await run.native.call("roleMail", "shown-before")
  const before = await showRoleMail(run, journal)
  expect(before.message).toContain(wordsOf("shown-before"))
  await seen(run, "the old session to lose its receipt", ({ roleCalls }) =>
    roleCalls.some((call) => call.startsWith("receipt ")),
  )

  await run.native.call("mailAroundClaim", NEXT, "right-before", "right-after")
  const next = await beginThread(run, NEXT)
  await seen(run, "the next session to ask for its token", asksForToken(NEXT))
  const { requests } = await run.native.look()
  expect(requests.at(-1)?.request.replaces).toEqual([THREAD])
  const shown = [await showRoleMail(run, next), await showRoleMail(run, next)]
  await seen(run, "the role's mail to be handled", (now) => now.roleMailWaiting === 0)
  const asked = (await run.native.look()).answersToThird.length
  await seen(run, "the third session to ask again", (now) => now.answersToThird.length > asked + 5)

  const now = await run.native.look()
  expect(new Set(now.answersToThird)).toEqual(new Set(["refused"]))
  expect(now.holder).toBe(NEXT)
  const words = shown.map(({ message }) => message).join("\n")
  for (const name of ["right-before", "right-after"]) {
    expect(words.split(wordsOf(name))).toHaveLength(2)
  }
  expect(run.queuedRuns()).toBe(3)
  expect(now.libraries.map(({ session, hasEnded }) => [session, hasEnded])).toEqual([
    [THREAD, true],
    [NEXT, false],
  ])
  expect(now.libraries.at(-1)?.wanted[0]).toEqual({ role: "reviewer", previous: THREAD })
})

test("a role's message that Codex's queue holds at a /new shows in the next session as a possible repeat", async () => {
  const { run } = await startSession()
  await takeRole(run)
  await run.native.call("roleMail", "in-the-queue")
  const held = await during(run, "the role's mail to reach Codex", run.nextRun())
  held.end()
  expect(held.message).not.toContain(MAY_BE_A_REPEAT)
  const shown = await showRoleMail(run, await beginThread(run, NEXT))
  expect(shown.message).toContain(wordsOf("in-the-queue"))
  expect(shown.message).toContain(MAY_BE_A_REPEAT)
  await seen(run, "the role's mail to be handled", (now) => now.roleMailWaiting === 0)
})

test("two /new in a row bring the role from its holder to the last session where the middle one never opened", async () => {
  const { run } = await startSession()
  await takeRole(run)
  await run.native.call("thirdAsks")
  await run.native.call("holdTokens")
  await beginThread(run, NEXT)
  await seen(run, "the middle session to ask for its token", asksForToken(NEXT))
  await run.native.call("roleMail", "between")
  const last = await beginThread(run, LAST)
  await seen(run, "the last session to ask for its token", asksForToken(LAST))
  await run.native.call("releaseTokens")

  const shown = await showRoleMail(run, last)
  expect(shown.message).toContain(wordsOf("between"))
  await seen(run, "the role's mail to be handled", (now) => now.roleMailWaiting === 0)
  await seen(run, "the old session to end", ({ libraries }) => libraries[0]?.hasEnded === true)
  const now = await run.native.look()
  expect(new Set(now.answersToThird)).toEqual(new Set(["refused"]))
  expect(now.holder).toBe(LAST)
  expect(now.libraries.map(({ session }) => session)).toEqual([THREAD, LAST])
  expect(now.libraries.at(-1)?.wanted[0]).toEqual({ role: "reviewer", previous: THREAD })
  expect(run.queuedRuns()).toBe(1)
})

test("a role of a session at work moves with the epoch that this session read", async () => {
  const { run } = await startSession()
  const epoch = await run.native.call("giveRole", THIRD)
  await takeRole(run)
  const { holder, roleCalls } = await run.native.look()
  expect(holder).toBe(THREAD)
  expect(roleCalls.filter((call) => call.startsWith("claim "))).toEqual([
    `claim reviewer hard seen ${epoch}`,
  ])
})

test("a role that moved after this session read its holder stays there, and the agent reads who has it", async () => {
  const { run } = await startSession({ roleHolder: LAST })
  await run.native.call("giveRole", THIRD)
  await run.native.call("moveRoleBeforeClaim", THREAD, LAST)
  const claim = run.callToolOnce("envoy_role_set", { role: ROLE })
  const { error } = await during(run, "the claim to be refused", claim)
  expect(error?.message).toContain(LAST)
  expect((await run.native.look()).holder).toBe(LAST)
})

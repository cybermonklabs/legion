import { expect, test } from "bun:test"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { give, NATIVE, NATIVE_ROW_MS, runNext, THREAD } from "./codex-native-session"
import { codexConversations, inputRows, type RelayedFrame } from "./codex-record-fixture"
import { HEAD, pullRequestFrames, topicOf } from "./pull-request-frames"

const open = codexConversations()
const ROW_MS = 20_000
const RELEASE = "POST /v1/interests/unsubscribe"

const relayed = (raw: string): RelayedFrame => ({
  subject: topicOf(raw),
  payload: raw,
})

test("on the relay, a Codex session sees no push, a short card of its checks, and stops following the pull request once its closed card is in the rollout", async () => {
  useRowGuard(ROW_MS)
  const pr = pullRequestFrames()
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await run.callTool("envoy_subscribe", { topics: [pr.follow] })
  await run.until("the follow at the listener", () => run.listed().includes(pr.follow))

  const push = run.send(relayed(pr.event("synchronize", HEAD)))
  await run.until("the push's answer", () => push.answers().includes("done"))
  expect(run.queuedRuns()).toBe(0)

  const shown = async (raw: string): Promise<string> => {
    const sent = run.send(relayed(raw))
    const queued = await run.nextRun()
    queued.end()
    journal.append(...inputRows(queued.message, queued.clientId))
    await run.until("the card's answer", () => sent.answers().includes("done"))
    return queued.message
  }
  const checks = await shown(pr.settlement(HEAD, "failed"))
  expect(checks).toContain("result: failed")
  expect(checks).toContain("every_run:")
  expect(checks).not.toContain("check_run_details")

  expect(await shown(pr.event("closed", HEAD))).toContain(pr.ended)
  await run.until("the listener to end the follows", () =>
    run.listed().every((topic) => !topic.startsWith(pr.topic)),
  )
  expect(run.releases).toContain(RELEASE)

  await run.kill()
  const before = run.registrations.length
  await run.start(journal)
  await run.until("the next registration", () => run.registrations.length > before)
  const topics = run.registrations.at(-1)?.topics ?? []
  expect(topics.filter((topic) => topic.startsWith(pr.topic))).toEqual([])
})

test("on the relay, a Codex session's Dispatch unsubscribe that names a pull request ends its follows and is reported", async () => {
  useRowGuard(ROW_MS)
  const pr = pullRequestFrames()
  const run = open(THREAD, { follows: [pr.topic, pr.follow] })
  const journal = run.rollout({ made: 1 })
  run.unsubscribes.push({
    event_id: "dispatch-pr",
    topics: [pr.follow],
    requested_at: new Date().toISOString(),
  })
  await run.start(journal)
  await run.until("the report", () => run.unsubscribeReports.length > 0)
  expect(run.unsubscribeReports).toEqual(["dispatch-pr"])
  expect(run.releases).toContain(RELEASE)
})

test("on the native path, a Codex session stops following the pull request once its closed card is in the rollout", async () => {
  useRowGuard(NATIVE_ROW_MS)
  const pr = pullRequestFrames()
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  await run.callTool("envoy_subscribe", { topics: [pr.follow] })
  const given = give(run, THREAD, "m-1", pr.event("closed", HEAD))
  const queued = await runNext(run, journal)
  expect(queued.message).toContain(pr.ended)
  expect(await given.word()).toBe("handled")
  const unfollows = async (): Promise<readonly string[]> => {
    const { libraries } = await run.native.look()
    return libraries
      .flatMap(({ changes }) => changes)
      .filter(({ kind, topic }) => kind === "unfollow" && topic.startsWith(pr.topic))
      .map(({ topic }) => topic)
  }
  await run.until("the native list to end the follows", async () => (await unfollows()).length > 0)
  expect(new Set(await unfollows())).toEqual(new Set([pr.topic, pr.follow]))
})

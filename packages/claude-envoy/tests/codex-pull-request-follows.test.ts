import { expect, test } from "bun:test"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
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

test.each([
  [false, false],
  [true, false],
  [true, true],
] as const)(
  "on the relay, a Codex restores a pending close across restart, listener failure %p and reopened %p",
  async (listenerFails, reopened) => {
    useRowGuard(ROW_MS)
    const pr = pullRequestFrames()
    const run = open(THREAD, { follows: [pr.topic, pr.follow] })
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

    run.refuseReleases(listenerFails)
    expect(await shown(pr.event("closed", HEAD))).toContain(pr.ended)
    await run.until("the close to request the follow removal", () => run.releases.includes(RELEASE))
    if (listenerFails) {
      expect(run.listed()).toContain(pr.follow)
    } else {
      await run.until("the listener to end the follows", () =>
        run.listed().every((topic) => !topic.startsWith(pr.topic)),
      )
    }
    if (reopened) {
      expect(await shown(pr.event("reopened", HEAD))).toContain(pr.name)
    }
    const rows = (await Bun.file(codexHostRecordsFile(run.state, THREAD)).text())
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
      .filter(({ kind }) => kind === "completion")
    expect(rows.some(({ payload }) => payload.pullRequestClose?.topics.includes(pr.follow))).toBe(
      true,
    )
    const previous = run.firstRegistration()?.instance

    await run.kill()
    run.refuseReleases(false)
    const before = run.registrations.length
    await run.start(journal)
    const next = await run.until("the new process to register", () =>
      run.registrations.slice(before).find(({ instance }) => instance !== previous),
    )
    if (reopened) {
      expect(next.topics.filter((topic) => topic.startsWith(pr.topic))).toEqual([
        pr.topic,
        pr.follow,
      ])
      expect(run.listed()).toContain(pr.follow)
    } else {
      await run.until("the release to survive the restart", () =>
        run.listed().every((topic) => !topic.startsWith(pr.topic)),
      )
    }
  },
)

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

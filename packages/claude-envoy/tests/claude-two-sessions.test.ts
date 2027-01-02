import { expect, test } from "bun:test"
import { until } from "@legion/test-fixtures/wait"
import { startNative } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { ELSEWHERE, SESSION } from "./stopped-session"

isolatePaneEnvironment()

test("one event that reaches two sessions of one process shows once in each, and its repeat to the first shows nothing", async () => {
  const words = "one event for both sessions"
  const raw = JSON.stringify({
    event_id: "evt-both",
    source: "github",
    source_event_id: "delivery-7",
    dedupe_key: "github.delivery-7",
    topic: "notifications.github.acme.widgets.pull_request.7",
    issued_at: 1,
    payload_summary: words,
  })
  const { envoy, machine, process } = await startNative()
  const shown = async () => [
    await machine.shown(words, SESSION),
    await machine.shown(words, ELSEWHERE),
  ]
  const switchTo = async (session: string): Promise<void> => {
    const before = envoy.libraries.length
    await process.change(session, "resume")
    await until(`the path of ${session} to open`, () => envoy.libraries.length > before)
  }
  expect(await envoy.library.give("m-1", raw)).toBe("handled")
  expect(await shown()).toEqual([1, 0])
  await switchTo(ELSEWHERE)
  expect(await envoy.library.give("m-2", raw)).toBe("handled")
  expect(await shown()).toEqual([1, 1])
  await switchTo(SESSION)
  expect(await envoy.library.give("m-3", raw)).toBe("handled-before")
  expect(await shown()).toEqual([1, 1])
})

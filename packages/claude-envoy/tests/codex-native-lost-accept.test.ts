import { beforeEach, expect, test } from "bun:test"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { give, NATIVE, NATIVE_ROW_MS, SEND, THREAD } from "./codex-native-session"
import { codexConversations } from "./codex-record-fixture"

const open = codexConversations()
beforeEach(() => useRowGuard(NATIVE_ROW_MS))

test("a command whose accept Dispatch stored just before a kill, with its answer lost, is refused to its person after the restart and never reaches the agent", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const raw = run.person(SEND, "/compact", { issuedAt: Date.now() }).payload
  const accepting = run.holdStep("accept")
  give(run, THREAD, "m-1", raw)
  await (await accepting).store()
  await run.kill()

  await run.start(journal, { native: NATIVE })
  expect(await give(run, THREAD, "m-1", raw).wordOrRun()).toBe("handled")
  expect(run.queuedRuns()).toBe(0)
  await run.until("the answer to reach Dispatch", () => run.dispatch.replies.length > 0)
  expect(run.dispatch.replies.map(({ body }) => body["command_outcome"])).toEqual(["refused"])
})

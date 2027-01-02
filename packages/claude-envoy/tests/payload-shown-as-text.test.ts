import { expect, spyOn, test } from "bun:test"
import { until } from "@legion/test-fixtures/wait"
import { claudeMailHarness } from "../src/claude-mail-harness"
import { startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import { FakeNotifier, noMod, sessionOptions, useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"

isolatePaneEnvironment()
const scratch = useScratchState()

const SESSION = "33333333-3333-4333-8333-333333333333"

test("an oversized layout shows as text, and the log names its event once, also when the message repeats", async () => {
  const nested = `${'{"a":'.repeat(9_999)}1${"}".repeat(9_999)}`
  const raw = JSON.stringify({
    event_id: "evt-deep",
    source: "agent",
    topic: `notifications.agent.${SESSION}`,
    payload: nested,
  })
  const warnings: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    if (String(chunk).includes("shown as its text")) warnings.push(String(chunk))
    return true
  })
  const notifier = new FakeNotifier()
  const envoy = new StandInEnvoy()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratch(), {
      native: envoy.options(claudeMailHarness(noMod())),
      notifier,
    }),
  )
  try {
    await until("the path to Envoy to open", () => envoy.libraries.length > 0)
    expect(await envoy.library.give("m-1", raw)).toBe("handled")
    expect(await envoy.library.give("m-2", raw)).toBe("handled-before")
    expect(notifier.notifications.map(({ eventId }) => eventId)).toEqual(["evt-deep"])
    expect(notifier.notifications[0]?.content).toContain(`\n  message: ${JSON.stringify(nested)}`)
    expect(warnings).toHaveLength(1)
    expect(warnings[0]).toContain("evt-deep")
    expect(warnings[0]).toContain("layout")
  } finally {
    await session.shutdown()
    stderr.mockRestore()
  }
})

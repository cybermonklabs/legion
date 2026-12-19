// Run by `test-environment.test.ts` as `bun test ./tests/fixtures/dispatch-settings-probe.ts`, so
// this package's bunfig.toml preloads apply as they do to its suite: prints whether a session of
// that test process's environment has Dispatch on, as the channel server resolves it, and which of
// the variables PROBE_NAMES lists the test process still holds.
import { test } from "bun:test"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"

test("a session's Dispatch and the variables left", async () => {
  const { dispatch } = await sessionDispatchSettings(
    sessionConfigFile("claude", process.env),
    process.env,
    { cwd: process.cwd(), session: "ses_claude" },
  )
  const names = (process.env["PROBE_NAMES"] ?? "").split(",")
  console.log(
    JSON.stringify({
      enabled: dispatch.enabled,
      left: names.filter((name) => process.env[name] !== undefined),
    }),
  )
})

// Run by `test-environment.test.ts` as `bun test ./tests/fixtures/dispatch-settings-probe.ts`, so
// this package's bunfig.toml preloads apply as they do to its suite: prints whether a session of
// that test process's environment has Dispatch on, as the channel server resolves it, and whether
// the test Postgres server a fixture reads (DISPATCH_TEST_DATABASE_URL) is still named.
import { test } from "bun:test"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"

test("a session's Dispatch", async () => {
  const { dispatch } = await sessionDispatchSettings(
    sessionConfigFile("claude", process.env),
    process.env,
    { cwd: process.cwd(), session: "ses_claude" },
  )
  console.log(
    JSON.stringify({
      enabled: dispatch.enabled,
      testDatabase: process.env["DISPATCH_TEST_DATABASE_URL"] !== undefined,
    }),
  )
})

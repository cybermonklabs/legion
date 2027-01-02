import { expect, test } from "bun:test"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import {
  nativeEvents,
  openedFor,
  ROW_TIMEOUT_MS,
  serverExit,
  startNativeServer,
  startSessionMod,
} from "./native-server"
import { isolatePaneEnvironment } from "./pane-environment"
import { reportReleaseFailures, rowReleases } from "./row-release"

const releases = rowReleases()
isolatePaneEnvironment()
reportReleaseFailures(releases)

test(
  "a hangup from the Claude process group closes the session's way to Envoy before the server exits",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const sessionId = "ses_hangup"
    const run = await startNativeServer({
      host: "claude",
      env: (stateDirectory) => ({
        CLAUDE_CODE_SESSION_ID: sessionId,
        CLAUDE_PLUGIN_DATA: stateDirectory,
      }),
      releases,
    })
    const mod = await startSessionMod(run, sessionId)
    releases.push(mod.stop)
    await openedFor(run, sessionId)

    run.server.kill("SIGHUP")
    expect(await serverExit(run, "the channel server's exit on SIGHUP")).toBe(0)
    const events = (await nativeEvents(run)).map(({ kind, session }) => ({ kind, session }))
    expect(events).toEqual([
      { kind: "opened", session: sessionId },
      { kind: "closed", session: sessionId },
    ])
  },
  ROW_TIMEOUT_MS,
)

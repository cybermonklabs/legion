import { expect, test } from "bun:test"
import { AGENT_STREAM_PROTOCOL } from "@legion/contracts"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { MOD_ROUTE_HEALTH, MOD_URL_BASE } from "../hooks/mod-protocol"
import { MOD_POLL_HOLD_VARIABLE, type ModLink, startModLink } from "../src/mod-link"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { sessionModSocket } from "./mod-socket-scratch"
import {
  answerOf,
  HEARTBEAT_MS,
  type NativeServer,
  openedFor,
  startNativeServer,
  startSessionMod,
  whileServing,
} from "./native-server"
import { rowReleases, settledNaming, UNCANCELLABLE } from "./row-release"

const BEFORE = "ses_view_before_clear"
const AFTER = "ses_view_after_clear"

const releases = rowReleases()

const healthOf = (run: NativeServer, session: string): Promise<Response> => {
  const unix = sessionModSocket(session, { XDG_RUNTIME_DIR: run.stateDirectory })
  return fetch(`${MOD_URL_BASE}${MOD_ROUTE_HEALTH}`, { unix })
}

const isHealthy = async (answer: Promise<Response>): Promise<boolean> =>
  (await answer.catch(() => undefined))?.ok === true

const clearTo = (run: NativeServer, next: string): Promise<void> =>
  settledNaming(
    "the hook's handoff file naming the new id (writeSessionHandoff)",
    writeSessionHandoff(sessionHandoffFile(run.stateDirectory, process.pid), next),
    { state: run.state, abandoned: UNCANCELLABLE },
  )

test("after a /clear the server names Claude Code's own new session at its mod socket, though ENVOY_SESSION_ID names another", async () => {
  useRowGuard(30_000)
  const run = await startNativeServer({
    host: "claude",
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: BEFORE,
      CLAUDE_PLUGIN_DATA: stateDirectory,
      ENVOY_SESSION_ID: "ses_of_the_pane",
    }),
    releases,
  })
  const probed = () => Promise.any([BEFORE, AFTER].map((session) => healthOf(run, session)))
  await whileServing(run, "the server to answer at its mod socket", () => isHealthy(probed()))
  await clearTo(run, AFTER)
  expect(await (await probed()).json()).toMatchObject({ sessionId: AFTER })
})

test("a server that finds its mod socket in use says so once, gets it once it is free, and then offers its delivery modes", async () => {
  useRowGuard(30_000)
  const holders: ModLink[] = []
  releases.push(async () => {
    for (const holder of holders) await holder.close()
  })
  const run = await startNativeServer({
    host: "claude",
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: BEFORE,
      CLAUDE_PLUGIN_DATA: stateDirectory,
      [MOD_POLL_HOLD_VARIABLE]: "250",
    }),
    prepare: async (stateDirectory) => {
      const env = { XDG_RUNTIME_DIR: stateDirectory }
      holders.push(await startModLink({ sessionId: BEFORE, env }))
    },
    releases,
  })
  const refusals = () => run.stderr().split("no link to this session's Claude Code mod").length - 1
  await whileServing(
    run,
    "the server to find its mod socket in use",
    async () => refusals() > 0,
  )
  await Bun.sleep(4 * HEARTBEAT_MS)
  expect(await run.native.hasOpened(BEFORE)).toBe(false)
  for (const holder of holders) await holder.close()
  await whileServing(run, "the server to get its mod socket", () =>
    isHealthy(healthOf(run, BEFORE)),
  )
  expect(refusals()).toBe(1)
  const mod = await startSessionMod(run, BEFORE)
  releases.push(mod.stop)
  await openedFor(run, BEFORE)
  const { libraries } = await run.native.look()
  expect(libraries.at(-1)?.capabilities).toEqual(["aside", "btw", "steer"])
})

test("a /clear the mod reported before the live view listened moves the view once the server adopts it, on a path with a token of the new id", async () => {
  useRowGuard(30_000)
  const run = await startNativeServer({
    host: "claude",
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: BEFORE,
      CLAUDE_PLUGIN_DATA: stateDirectory,
    }),
    releases,
  })
  await run.native.call("holdTokens")
  const mod = await startSessionMod(run, BEFORE)
  releases.push(mod.stop)
  await settledNaming(
    "the server to take the mod's session-id event",
    mod.send({ kind: "session-id", sessionId: AFTER }),
    { state: run.state },
  )
  await run.native.call("releaseTokens")
  await openedFor(run, BEFORE)
  const replay = { type: "replay", v: AGENT_STREAM_PROTOCOL }
  await answerOf(run, BEFORE, replay)

  await clearTo(run, AFTER)
  await openedFor(run, AFTER)
  await answerOf(run, AFTER, replay)
  await whileServing(run, "the old session's path to close", async () => {
    return !(await run.native.hasOpened(BEFORE))
  })
  const { requests } = await run.native.look()
  expect(new Set(requests.map(({ session }) => session))).toEqual(new Set([BEFORE, AFTER]))
})

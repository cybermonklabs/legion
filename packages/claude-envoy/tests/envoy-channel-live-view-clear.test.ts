import { expect, test } from "bun:test"
import { agentStreamControlSubject } from "@legion/contracts"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { MOD_ROUTE_HEALTH, MOD_URL_BASE } from "../hooks/mod-protocol"
import { MOD_POLL_HOLD_VARIABLE, type ModLink, startModLink } from "../src/mod-link"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { waitFor } from "./channel-session-harness"
import { sessionModSocket } from "./mod-socket-scratch"
import {
  count,
  ROW_TIMEOUT_MS,
  type SessionBroker,
  sessionBroker,
  startReopenServer,
  startSessionMod,
} from "./reopen-server"
import { rowReleases, settledNaming, UNCANCELLABLE } from "./row-release"

const BEFORE = "ses_view_before_clear"
const AFTER = "ses_view_after_clear"

const releases = rowReleases()

async function startWithEarlyClear(broker?: SessionBroker) {
  const held = Promise.withResolvers<void>()
  const run = await startReopenServer({
    sessionId: BEFORE,
    ...(broker === undefined ? {} : { nonce: "fake-nonce" }),
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: BEFORE,
      CLAUDE_PLUGIN_DATA: stateDirectory,
      ...broker?.env,
    }),
    awaitRegistration: false,
    onRequest: (method, path) =>
      method === "POST" && path === "/v1/interests/subscribe" ? held.promise : undefined,
    releases,
  })
  releases.push(async () => held.resolve())
  const { mod } = await startSessionMod(run, BEFORE)
  releases.push(mod.stop)
  await settledNaming(
    "the server to take the mod's session-id event",
    mod.send({ kind: "session-id", sessionId: AFTER }),
    { state: run.state },
  )
  held.resolve()
  await waitFor(
    async () => run.broker.subscribed.includes(agentStreamControlSubject(BEFORE)),
    "the live view started on the id the server had",
    run.state,
  )
  return run
}

test("after a /clear the server names Claude Code's own new session at its mod socket, though ENVOY_SESSION_ID names another", async () => {
  useRowGuard(30_000)
  const run = await startReopenServer({
    sessionId: "ses_of_the_pane",
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: BEFORE,
      CLAUDE_PLUGIN_DATA: stateDirectory,
      ENVOY_SESSION_ID: "ses_of_the_pane",
    }),
    releases,
  })
  const probed = () =>
    Promise.any(
      [BEFORE, AFTER].map((session) => {
        const unix = sessionModSocket(session, { XDG_RUNTIME_DIR: run.stateDirectory })
        return fetch(`${MOD_URL_BASE}${MOD_ROUTE_HEALTH}`, { unix })
      }),
    )
  await waitFor(
    async () => (await probed().catch(() => undefined))?.ok === true,
    "the server to answer at its mod socket",
    run.state,
  )
  await settledNaming(
    "the hook's handoff file naming the new id (writeSessionHandoff)",
    writeSessionHandoff(sessionHandoffFile(run.stateDirectory, process.pid), AFTER),
    { state: run.state, abandoned: UNCANCELLABLE },
  )
  expect(await (await probed()).json()).toMatchObject({ sessionId: AFTER })
})

test("a server that finds its mod socket in use says so once, gets it once it is free, and then offers its delivery modes", async () => {
  useRowGuard(30_000)
  const holders: ModLink[] = []
  releases.push(async () => {
    for (const holder of holders) await holder.close()
  })
  const run = await startReopenServer({
    sessionId: BEFORE,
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
  const { registrations } = run
  const beats = async (more: number, orSooner = async () => false): Promise<void> => {
    const enough = registrations.length + more
    await waitFor(
      async () => (await orSooner()) || registrations.length >= enough,
      `${more} more heartbeats`,
      run.state,
    )
  }
  const refusals = () => count(run.stderr(), "no link to this session's Claude Code mod")
  const isInView = () => run.broker.subscribed.includes(agentStreamControlSubject(BEFORE))
  await waitFor(async () => refusals() > 0, "the server to find its mod socket in use", run.state)
  await beats(4)
  expect(isInView()).toBe(false)
  for (const holder of holders) await holder.close()
  const unix = sessionModSocket(BEFORE, { XDG_RUNTIME_DIR: run.stateDirectory })
  let isServed = false
  await beats(20, async () => {
    const answer = await fetch(`${MOD_URL_BASE}${MOD_ROUTE_HEALTH}`, { unix }).catch(
      () => undefined,
    )
    isServed = answer?.ok === true
    return isServed
  })
  expect({ isServed, refusals: refusals() }).toEqual({ isServed: true, refusals: 1 })
  await waitFor(async () => isInView(), "the live view of the session", run.state)
  const { mod } = await startSessionMod(run, BEFORE)
  releases.push(mod.stop)
  await waitFor(
    async () => JSON.stringify(registrations.at(-1)?.["capabilities"] ?? []) !== "[]",
    "the delivery modes of a session whose mod polls",
    run.state,
  )
})

test(
  "a /clear the mod reported before the live view listened moves the view once the server adopts it",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const run = await startWithEarlyClear()
    await settledNaming(
      "the hook's handoff file naming the new id (writeSessionHandoff)",
      writeSessionHandoff(sessionHandoffFile(run.stateDirectory, process.pid), AFTER),
      { state: run.state, abandoned: UNCANCELLABLE },
    )
    await waitFor(
      async () => run.sessions.includes(AFTER),
      "the server to adopt the /clear and register the new id",
      run.state,
    )
    await waitFor(
      async () => run.broker.subscribed.includes(agentStreamControlSubject(AFTER)),
      "the live view's control subject under the new id",
      () => `${run.state()}\nsubscribed: ${JSON.stringify(run.broker.subscribed)}`,
    )
    expect(run.broker.unsubscribed).toContain(agentStreamControlSubject(BEFORE))
    expect(
      run.broker.subscribed.filter((subject) => subject === agentStreamControlSubject(AFTER)),
    ).toHaveLength(1)
  },
  ROW_TIMEOUT_MS,
)

test(
  "under the session's broker token, that view takes the new id's control subject once the connection presents the new id's token",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const tokens = await sessionBroker()
    releases.push(tokens.stop)
    const run = await startWithEarlyClear(tokens)
    const control = agentStreamControlSubject(AFTER)
    const tradedAt = tokens.minted.length
    await settledNaming(
      "the hook's handoff file naming the new id (writeSessionHandoff)",
      writeSessionHandoff(sessionHandoffFile(run.stateDirectory, process.pid), AFTER),
      { state: run.state, abandoned: UNCANCELLABLE },
    )
    await waitFor(
      async () => run.broker.subscribed.includes(control),
      "the live view's control subject under the new id",
      () => `${run.state()}\nsubscribed: ${JSON.stringify(run.broker.subscribed)}`,
    )
    const taken = run.broker.subscribed.flatMap((subject, index) =>
      subject === control ? [index] : [],
    )
    expect(taken).toHaveLength(1)
    const presented = run.broker.connects[(run.broker.subscribedAfter[taken[0] ?? 0] ?? 0) - 1]
    await run.checkConnects(
      tokens.minted.slice(tradedAt).includes(String(presented?.["auth_token"])),
      "the new id's control subject was taken on a connection presenting no token traded for it",
    )
  },
  ROW_TIMEOUT_MS,
)

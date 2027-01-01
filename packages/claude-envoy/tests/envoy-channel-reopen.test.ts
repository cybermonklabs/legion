import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { join } from "node:path"
import { agentStreamControlSubject, legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { settled, until } from "@legion/test-fixtures/wait"
import { nkeys } from "@nats-io/nats-core"
import {
  MOD_INSTANCE_HEADER,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_URL_BASE,
  type ModRequestsBody,
} from "../hooks/mod-protocol"
import { claudeHostRecordsFile } from "../src/claude-session"
import { MOD_POLL_HOLD_VARIABLE } from "../src/mod-link"
import { sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import { waitFor } from "./channel-session-harness"
import { sessionModSocket } from "./mod-socket-scratch"
import {
  count,
  prepareTranscript,
  type ReopenServer,
  type ReopenServerOptions,
  ROW_TIMEOUT_MS,
  serverExit,
  sessionBroker,
  startReopenServer,
  startSessionMod,
  whileServing,
} from "./reopen-server"
import { rowReleases } from "./row-release"

const SESSION = "ses_reopen"
const CONTROL = agentStreamControlSubject(SESSION)
const DIRECT = legacyAgentSubject(SESSION)

const releases = rowReleases()

function startServer(
  options: Pick<ReopenServerOptions, "nonce" | "waitForStart"> & {
    readonly env?: Readonly<Record<string, string>>
  } = {},
): Promise<ReopenServer> {
  return startReopenServer({
    sessionId: SESSION,
    ...(options.nonce === undefined ? {} : { nonce: options.nonce }),
    ...(options.waitForStart === undefined ? {} : { waitForStart: options.waitForStart }),
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: SESSION,
      CLAUDE_PLUGIN_DATA: stateDirectory,
      ...options.env,
    }),
    releases,
  })
}

async function sessionMod(
  run: Pick<ReopenServer, "stateDirectory" | "server" | "stderr">,
  writeGate?: Promise<void>,
  transcriptSession = SESSION,
) {
  const transcript = await prepareTranscript(run.stateDirectory, transcriptSession)
  const result = await startSessionMod(run, transcriptSession, transcript, writeGate)
  releases.push(result.mod.stop)
  const notices = (heading: string) =>
    result.mod
      .madeOf("session.message")
      .filter((args) => args.eventId === undefined && args.message.text.includes(heading))
  return { mod: result.mod, notices, transcriptWritten: result.transcriptWritten.bind(result) }
}

function deliversCard(broker: ReopenServer["broker"], eventId: string): () => readonly string[] {
  const reply = `_INBOX.${eventId}`
  broker.deliverRelay(SESSION, {
    subject: DIRECT,
    seq: 1,
    payload: JSON.stringify({
      event_id: eventId,
      source: "agent",
      source_session: "ses_peer",
      topic: DIRECT,
      dedupe_key: `delivery-of-${eventId}`,
      issued_at: 1_760_000_000_000,
      payload_summary: "peer message",
    }),
    reply,
  })
  return () =>
    broker.published.filter(({ subject }) => subject === reply).map(({ payload }) => payload)
}

test("a session without records, served under another id than its transcript's, answers done once its card's line is stored", async () => {
  useRowGuard(60_000)
  const transcriptSession = "ses_transcript"
  const run = await startServer({
    env: { CLAUDE_CODE_SESSION_ID: transcriptSession, ENVOY_SESSION_ID: SESSION },
  })
  const { broker, state } = run
  const writeGate = Promise.withResolvers<void>()
  const { mod, transcriptWritten } = await sessionMod(run, writeGate.promise, transcriptSession)
  await waitFor(async () => run.relaySubscriptions() === 1, "the relay subscription", state)
  const answers = deliversCard(broker, "evt-without-records")
  await waitFor(
    async () =>
      mod.madeOf("session.message").some((args) => args.eventId === "evt-without-records"),
    "the mod to show the card",
    state,
  )
  expect(answers()).toEqual(["received"])
  writeGate.resolve()
  await transcriptWritten()
  await waitFor(async () => answers().includes("done"), "the frame to be answered done", state)
  const records = claudeHostRecordsFile(join(run.stateDirectory, ".claude"), SESSION)
  expect(existsSync(records)).toBe(false)
}, 60_000)

test("a card that waits at the mod of a terminal goes back to the relay once that mod is gone", async () => {
  useRowGuard(30_000)
  const transcriptSession = "ses_transcript"
  const run = await startServer({
    env: {
      CLAUDE_CODE_SESSION_ID: transcriptSession,
      ENVOY_SESSION_ID: SESSION,
      [MOD_POLL_HOLD_VARIABLE]: "250",
    },
  })
  const { broker, state, stateDirectory } = run
  await prepareTranscript(stateDirectory, transcriptSession)
  const unix = sessionModSocket(transcriptSession, { XDG_RUNTIME_DIR: stateDirectory })
  const posts = async (mod: string, route: string, body: unknown): Promise<Response> =>
    await fetch(`${MOD_URL_BASE}${route}`, {
      unix,
      method: "POST",
      headers: { [MOD_INSTANCE_HEADER]: mod },
      body: JSON.stringify(body),
    })
  const isAdmitted = async (mod: string): Promise<boolean> => {
    const named = { events: [{ kind: "session-id", sessionId: transcriptSession }] }
    return (await posts(mod, MOD_ROUTE_EVENTS, named).catch(() => undefined))?.ok === true
  }
  await waitFor(() => isAdmitted("closed"), "the server to take the first mod", state)
  await waitFor(async () => run.relaySubscriptions() === 1, "the relay subscription", state)
  const eventId = "evt-of-a-closed-terminal"
  const answers = deliversCard(broker, eventId)
  const takesCard = async (): Promise<boolean> => {
    const polled = await posts("closed", MOD_ROUTE_REQUESTS, {})
    const { requests } = (await polled.json()) as ModRequestsBody
    const card = requests.find(
      ({ args, call }) => call === "session.message" && args.eventId === eventId,
    )
    if (card === undefined) return false
    const value = { as: "row", uuid: "row-1", waits: true }
    await posts("closed", MOD_ROUTE_RESULTS, { results: [{ id: card.id, ok: true, value }] })
    return true
  }
  await waitFor(takesCard, "the mod to take the card", state)
  const before = answers()
  await waitFor(() => isAdmitted("next"), "the server to take the next mod", state)
  for (let poll = 0; poll < 8 && !answers().includes("nak"); poll += 1) {
    await posts("next", MOD_ROUTE_REQUESTS, {})
  }
  expect({ before, isBack: answers().includes("nak") }).toEqual({
    before: ["received"],
    isBack: true,
  })
})

// If this test fails because it is brittle, delete it.
test(
  "a NATS connection closed for good while the session runs is dialed again: the outage is told once naming why, and the relay reopens on the new connection",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const run = await startServer()
    const { broker, gate, stderr, state } = run
    const writeGate = Promise.withResolvers<void>()
    const { mod, notices, transcriptWritten } = await sessionMod(run, writeGate.promise)
    const shown = (eventId: string) =>
      mod.madeOf("session.message").filter((args) => args.eventId === eventId)
    const controlSubscriptions = () =>
      broker.subscribed.filter((subject) => subject === CONTROL).length

    await waitFor(
      async () => controlSubscriptions() === 1,
      "the live view's control subject",
      state,
    )
    const firstEpoch = run.deliveries.at(-1)?.epoch
    await run.closeForGood()

    await waitFor(
      async () =>
        count(stderr(), "; dialing again in") >= 2 &&
        stderr().includes("registry heartbeat failed (this session holds no relay subject") &&
        notices("Envoy inbound unavailable").length > 0,
      "refused redials, a refused heartbeat and the outage notice",
      state,
    )
    expect(stderr()).toContain(
      "envoy-channel: the NATS connection closed for good (Authorization Violation); dialing a new one",
    )
    expect(stderr()).toContain(
      "could not connect to NATS at the server ENVOY_NATS_URL names presenting no credential:",
    )
    expect(stderr()).not.toContain(gate.url.slice("nats://".length))
    const why =
      "this session holds no relay subject, so the listener can give it no consumer and it can receive nothing, because its relay subject could not be opened: Authorization Violation"
    expect(notices("Envoy inbound unavailable")).toHaveLength(1)
    expect(notices("Envoy inbound unavailable")[0]?.message.text).toContain(why)
    expect(notices("Envoy inbound unavailable")[0]?.message.kind).toBe("status")
    expect(count(stderr(), `envoy-channel: this session receives nothing (${why})`)).toBe(1)
    expect(count(stderr(), "this session receives nothing")).toBe(1)

    const refusedUntil = run.deliveries.length
    gate.open()
    await waitFor(
      async () =>
        run.relaySubscriptions() === 2 &&
        broker.liveConnections === 1 &&
        run.deliveries.slice(refusedUntil).some((asked) => asked.epoch !== firstEpoch),
      "the relay subscription on a new connection and a registration of a new epoch",
      state,
    )
    await waitFor(
      async () => controlSubscriptions() === 2,
      "the live view's control subject on the new connection",
      state,
    )

    broker.deliverRelay(SESSION, {
      subject: DIRECT,
      seq: 3,
      payload: JSON.stringify({
        event_id: "evt-after-reopen",
        source: "agent",
        source_session: "ses_peer",
        topic: DIRECT,
        dedupe_key: "delivery-after-reopen",
        issued_at: 1_760_000_000_000,
        payload_summary: "peer message after the reopen",
      }),
      reply: "_INBOX.after-reopen",
    })
    const answers = () =>
      broker.published
        .filter((frame) => frame.subject === "_INBOX.after-reopen")
        .map((frame) => frame.payload)
    let gateResolved = false
    let doneBeforeGate: boolean | undefined
    const doneArrived = broker.until(() => {
      if (!answers().includes("done")) return false
      doneBeforeGate = !gateResolved
      return true
    })
    await waitFor(
      async () => shown("evt-after-reopen").length === 1 && answers().includes("received"),
      "the mod to have shown the event and received to be answered, before the transcript row",
      state,
    )
    writeGate.resolve()
    await transcriptWritten()
    gateResolved = true
    await doneArrived
    expect(doneBeforeGate).toBe(false)
    expect(shown("evt-after-reopen")).toHaveLength(1)
    expect(answers()).toEqual(["received", "done"])

    await waitFor(
      async () =>
        notices("Envoy inbound restored").length > 0 &&
        stderr().includes("envoy-channel: this session receives again"),
      "the restored notice, in the session and on stderr",
      state,
    )
    expect(notices("Envoy inbound restored")).toHaveLength(1)
    expect(notices("Envoy inbound restored")[0]?.message.kind).toBe("status")
    expect(
      count(stderr(), "envoy-channel: this session receives again: a registration was accepted"),
    ).toBe(1)
    expect(notices("Envoy inbound unavailable")).toHaveLength(1)
  },
  ROW_TIMEOUT_MS,
)

test(
  "a stop while the server dials a new NATS connection ends the dials, and the server exits leaving no connection open",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const run = await startServer()
    const { broker, gate, server, stderr, state } = run
    await run.closeForGood()
    await waitFor(async () => count(stderr(), "; dialing again in") >= 1, "a refused redial", state)
    const accepted = broker.connections
    broker.holdNext()
    gate.open()
    await waitFor(async () => broker.connections > accepted, "a redial in flight", state)
    const registered = run.deliveries.length

    server.kill("SIGTERM")
    const exited = await serverExit(run, "the server's exit after SIGTERM")
    expect(exited).toBe(0)
    await run.stderrEnded

    broker.release()
    await waitFor(async () => broker.liveConnections === 0, "no connection left open", state)
    expect(run.requests).toContain(`DELETE /v1/sessions/${SESSION}`)
    expect(run.relaySubscriptions()).toBe(1)
    expect(run.deliveries).toHaveLength(registered)
    expect(stderr()).not.toContain("Claude Envoy channel server failed")
    expect(stderr()).not.toContain("gave up opening a new NATS connection")
  },
  ROW_TIMEOUT_MS,
)

test("a reopen refused for good under an nkey seed is dialed again at the next heartbeat, and the relay reopens once the hub admits", async () => {
  const user = nkeys.createUser()
  const run = await startServer({
    nonce: "fake-nonce",
    waitForStart: until,
    env: { NATS_NKEY_SEED: new TextDecoder().decode(user.getSeed()) },
  })
  const { broker, stderr } = run
  const { notices } = await sessionMod(run)
  const gaveUp = "envoy-channel: gave up opening a new NATS connection"
  const awaitServing = (what: string, condition: () => boolean): Promise<true> =>
    until(what, whileServing(run, condition)).catch((error: unknown) => {
      throw new Error(
        `${String(error)}; unavailable=${notices("Envoy inbound unavailable").length} restored=${notices("Envoy inbound restored").length}; ${run.state()}`,
        { cause: error },
      )
    })
  await run.checkConnects(
    broker.connects[0]?.["nkey"] === user.getPublicKey(),
    "the start's CONNECT does not sign with the seed",
  )
  const firstEpoch = run.deliveries.at(-1)?.epoch
  broker.refuseConnects = true
  await settled("the refused NATS clients to close", broker.closeClients())
  await awaitServing(
    "a reopen refused for good, and another at a later heartbeat",
    () => count(stderr(), gaveUp) >= 2 && notices("Envoy inbound unavailable").length > 0,
  )
  expect(stderr()).toContain(
    `${gaveUp} (could not connect to NATS at the server ENVOY_NATS_URL names presenting an nkey seed: Authorization Violation); dialing again at the next heartbeat`,
  )
  expect(
    stderr()
      .split("\n")
      .filter((line) => line.includes("Authorization Violation; dialing again in")),
  ).toEqual([])
  expect(notices("Envoy inbound unavailable")).toHaveLength(1)
  expect(notices("Envoy inbound unavailable")[0]?.message.text).toContain(
    "because its relay subject could not be opened: Authorization Violation",
  )
  expect(count(stderr(), "this session receives nothing")).toBe(1)

  const refusedUntil = run.deliveries.length
  broker.refuseConnects = false
  await awaitServing(
    "the relay on a heartbeat's new connection, and the restored notice, in the session and on stderr",
    () =>
      run.relaySubscriptions() === 2 &&
      broker.liveConnections === 1 &&
      run.deliveries.slice(refusedUntil).some((asked) => asked.epoch !== firstEpoch) &&
      notices("Envoy inbound restored").length > 0 &&
      stderr().includes("envoy-channel: this session receives again"),
  )
  await run.checkConnects(
    broker.connects.at(-1)?.["nkey"] === user.getPublicKey(),
    "the new connection's CONNECT does not sign with the seed",
  )
  expect(notices("Envoy inbound restored")).toHaveLength(1)
  expect(
    count(stderr(), "envoy-channel: this session receives again: a registration was accepted"),
  ).toBe(1)
  expect(notices("Envoy inbound unavailable")).toHaveLength(1)
})

test(
  "under the session's broker token a connection closed for good is reopened presenting a token, and a /clear after it moves the new connection to the new id",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const tokens = await sessionBroker()
    releases.push(tokens.stop)
    const next = "ses_reopen_next"
    const started = await startServer({ nonce: "fake-nonce", env: tokens.env })
    const { broker, stderr, state } = started
    const tokenOf = (connect: Record<string, unknown> | undefined): string =>
      String(connect?.["auth_token"])
    await started.checkConnects(
      tokens.minted.includes(tokenOf(broker.connects[0])),
      "the start's CONNECT presents no token the broker minted",
    )
    const firstEpoch = started.deliveries.at(-1)?.epoch

    const closedAt = broker.connects.length
    const acceptedAt = broker.connections
    broker.nonce = undefined
    await broker.dropClients()
    await waitFor(
      async () => broker.connections > acceptedAt,
      "the reconnect the hub greeted with no nonce",
      state,
    )
    broker.nonce = "fake-nonce"
    await waitFor(
      async () =>
        started.relaySubscriptions() === 2 &&
        broker.liveConnections === 1 &&
        started.deliveries.some((asked) => asked.epoch !== firstEpoch),
      "the relay on a new connection, registered at a new epoch",
      state,
    )
    expect(stderr()).toContain(
      "envoy-channel: the NATS connection closed for good (NATS_AUTH is broker, but the NATS server sent no nonce to sign",
    )
    await started.checkConnects(
      tokens.minted.includes(tokenOf(broker.connects.slice(closedAt).at(-1))),
      "the new connection's CONNECT presents no token the broker minted",
    )

    const clearedAt = broker.connects.length
    const tradedAt = tokens.minted.length
    await writeSessionHandoff(sessionHandoffFile(started.stateDirectory, process.pid), next)
    await waitFor(
      async () =>
        started.sessions.includes(next) &&
        broker.subscribed.includes(deliverSubject(next)) &&
        started.requests.includes(`DELETE /v1/sessions/${SESSION}`) &&
        stderr().includes(`envoy: session id changed ${SESSION} -> ${next}; re-registered`),
      "the new id's relay subject and registration",
      state,
    )
    const traded = tokens.minted.slice(tradedAt)
    expect(traded.length).toBeGreaterThan(0)
    await started.checkConnects(
      broker.connects.slice(clearedAt).some((connect) => traded.includes(tokenOf(connect))),
      "no CONNECT after the /clear presents the token traded for it",
    )
  },
  ROW_TIMEOUT_MS,
)

test(
  "a /clear while the NATS connection is closed for good waits for the new connection and completes on it",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const run = await startServer()
    const { broker, gate, stderr, state } = run
    const next = "ses_reopen_next"
    await run.closeForGood()
    await writeSessionHandoff(sessionHandoffFile(run.stateDirectory, process.pid), next)
    await Bun.sleep(1_500)
    expect(run.sessions).not.toContain(next)
    expect(run.requests).not.toContain(`DELETE /v1/sessions/${SESSION}`)

    gate.open()
    await waitFor(
      async () =>
        run.sessions.includes(next) &&
        broker.subscribed.includes(deliverSubject(next)) &&
        run.requests.includes(`DELETE /v1/sessions/${SESSION}`) &&
        stderr().includes(`envoy: session id changed ${SESSION} -> ${next}; re-registered`),
      "the /clear completed on the new connection",
      state,
    )
    expect(broker.liveConnections).toBe(1)
    expect(run.deliveries[run.sessions.lastIndexOf(next)]).toMatchObject({ consumer: true })
  },
  ROW_TIMEOUT_MS,
)

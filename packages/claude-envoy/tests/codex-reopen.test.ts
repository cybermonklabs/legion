import { expect, test } from "bun:test"
import { readdir, readFile } from "node:fs/promises"
import { join } from "node:path"
import { agentStreamControlSubject, legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { until } from "@legion/test-fixtures/wait"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { waitFor } from "./channel-session-harness"
import { codexWrites, inputRows } from "./codex-record-fixture"
import {
  CODEX_QUEUED,
  CODEX_ROLLOUT,
  codexSession as codexSessionFor,
  count,
  ROW_TIMEOUT_MS,
  serverExit,
  startReopenServer,
} from "./reopen-server"
import { rowReleases } from "./row-release"

const SESSION = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b"
const CONTROL = agentStreamControlSubject(SESSION)
const DIRECT = legacyAgentSubject(SESSION)
const QUEUED = CODEX_QUEUED
const codexSession = codexSessionFor(SESSION)

const releases = rowReleases()

// If this test fails because it is brittle, delete it.
test(
  "a Codex session's NATS connection closed for good is dialed again: the relay reopens on a new connection at a new epoch, and the end of the outage is told once",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const run = await startReopenServer({
      sessionId: SESSION,
      args: ["--host", "codex"],
      env: (stateDirectory) => ({ PLUGIN_DATA: stateDirectory }),
      prepare: codexSession,
      releases,
    })
    const { broker, gate, stderr, state } = run
    const queued = (): Promise<string> =>
      readFile(join(run.stateDirectory, QUEUED), "utf8").catch(() => "")
    const waiting = async (): Promise<string> => {
      const directory = join(codexInboxDirectory(run.stateDirectory, SESSION), "waiting")
      const names = (await readdir(directory).catch(() => [] as string[])).sort()
      const lines = await Promise.all(
        names.map((name) => readFile(join(directory, name), "utf8").catch(() => "")),
      )
      return lines.join("\n")
    }
    const controlSubscriptions = (): number =>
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
        count(await waiting(), "Envoy inbound unavailable") === 1 &&
        stderr().includes("envoy-channel: this session receives nothing ("),
      "the outage told in the session and on stderr",
      state,
    )
    expect(await waiting()).toContain(
      "because its relay subject could not be opened: Authorization Violation",
    )
    expect(count(await queued(), "Envoy inbound unavailable")).toBe(0)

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
        event_id: "evt-codex-after-reopen",
        source: "agent",
        source_session: "ses_peer",
        topic: DIRECT,
        dedupe_key: "delivery-codex-after-reopen",
        issued_at: 1_760_000_000_000,
        payload_summary: "codex peer message after the reopen",
      }),
      reply: "_INBOX.codex-after-reopen",
    })
    const answers = (): string[] =>
      broker.published
        .filter((frame) => frame.subject === "_INBOX.codex-after-reopen")
        .map((frame) => frame.payload)
    const argument = await until(
      "the frame relayed on the new connection to be queued",
      async () => (await queued()).split("--message=")[1],
    )
    codexWrites(join(run.stateDirectory, CODEX_ROLLOUT), ...inputRows(argument.slice(0, -1)))
    await waitFor(
      async () => answers().includes("done"),
      "the frame relayed on the new connection to be answered done at its row",
      state,
    )
    expect(answers()).toEqual(["received", "done"])
    expect(count(await queued(), "codex peer message after the reopen")).toBe(1)

    await waitFor(
      async () =>
        count(await waiting(), "Envoy inbound restored") === 1 &&
        stderr().includes("envoy-channel: this session receives again"),
      "the end of the outage told in the session and on stderr",
      state,
    )
    expect(count(stderr(), "envoy-channel: this session receives again")).toBe(1)
    expect(count(await waiting(), "Envoy inbound unavailable")).toBe(1)
    expect(count(await queued(), "Envoy inbound")).toBe(0)
    expect(stderr()).toContain(
      "envoy-channel: the NATS connection closed for good (Authorization Violation); dialing a new one",
    )
  },
  ROW_TIMEOUT_MS,
)

test(
  "a Codex session whose GitHub topics were withheld before its consumer failed starts a turn for their return, and none for the consumer's",
  async () => {
    useRowGuard(60_000)
    let refusal: { readonly error: string; readonly reason: string } | undefined
    const run = await startReopenServer({
      sessionId: SESSION,
      args: ["--host", "codex"],
      env: (stateDirectory) => ({ PLUGIN_DATA: stateDirectory }),
      prepare: codexSession,
      onRequest: (method, path) =>
        method === "POST" && path === "/v1/interests/subscribe" && refusal !== undefined
          ? Response.json(refusal, { status: 503 })
          : undefined,
      releases,
    })
    const { state } = run
    const queued = (): Promise<string> =>
      readFile(join(run.stateDirectory, QUEUED), "utf8").catch(() => "")
    const waiting = async (): Promise<string> => {
      const directory = join(codexInboxDirectory(run.stateDirectory, SESSION), "waiting")
      const names = await readdir(directory).catch(() => [] as string[])
      const lines = await Promise.all(
        names.map((name) => readFile(join(directory, name), "utf8").catch(() => "")),
      )
      return lines.join("\n")
    }

    refusal = { error: "the repositories could not be read", reason: "repositories_unknown" }
    await waitFor(
      async () => count(await queued(), "Envoy GitHub topics withheld") === 1,
      "the withheld GitHub topics to be queued as a turn",
      state,
    )
    refusal = { error: "the consumer could not be read", reason: "consumer_error" }
    await waitFor(
      async () => count(await waiting(), "Envoy inbound unavailable") === 1,
      "the failed consumer told as a waiting status line",
      state,
    )
    refusal = undefined
    await waitFor(
      async () => count(await waiting(), "Envoy inbound restored") === 1,
      "the consumer's return told as a waiting status line",
      state,
    )
    await waitFor(
      async () => count(await queued(), "Envoy GitHub topics followed again") === 1,
      "the return of the GitHub topics to be queued as a turn",
      state,
    )
    expect(count(await queued(), "Envoy inbound")).toBe(0)
    expect(count(await waiting(), "Envoy GitHub topics")).toBe(0)
  },
  60_000,
)

// If this test fails because it is brittle, delete it.
test(
  "a stop while a Codex session's start waits on its flush ends the start at once, and the server exits leaving no connection open",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const interests = `/v1/interests/${SESSION}`
    const run = await startReopenServer({
      sessionId: SESSION,
      args: ["--host", "codex"],
      env: (stateDirectory) => ({ PLUGIN_DATA: stateDirectory }),
      prepare: codexSession,
      awaitRegistration: false,
      onRequest: (method, path, broker) => {
        if (method === "GET" && path === interests) broker.answerPings = false
      },
      releases,
    })
    const { broker, server, stderr, state } = run
    await waitFor(
      async () => run.requests.includes(`GET ${interests}`),
      "the start to read the listener's interests, the step before its flush",
      state,
    )
    expect(run.sessions).toEqual([])
    server.kill("SIGTERM")
    const exited = await serverExit(run, "the server's exit after SIGTERM")
    expect({ exited, stderr: stderr() }).toMatchObject({ exited: 0 })
    await run.stderrEnded
    expect(stderr()).not.toContain("Codex Envoy channel server failed")
    expect(run.sessions).toEqual([])
    await waitFor(async () => broker.liveConnections === 0, "no connection left open", state)
  },
  ROW_TIMEOUT_MS,
)

test(
  "a stop while a Codex session's first dial is dialed again ends the dial, and the server exits as an asked-for stop does",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const run = await startReopenServer({
      sessionId: SESSION,
      args: ["--host", "codex"],
      env: (stateDirectory) => ({ PLUGIN_DATA: stateDirectory }),
      prepare: codexSession,
      awaitRegistration: false,
      gateOpen: false,
      brokerHost: "127.86.0.4",
      releases,
    })
    const { broker, server, stderr, state } = run
    await waitFor(
      async () => stderr().includes("; dialing again in"),
      "a refused dial dialed again",
      state,
    )
    server.kill("SIGTERM")
    const exited = await serverExit(run, "the server's exit after SIGTERM")
    await run.stderrEnded
    expect({ exited, stderr: stderr() }).toMatchObject({ exited: 0 })
    expect(stderr()).not.toContain("Codex Envoy channel server failed")
    expect(run.sessions).toEqual([])
    expect(broker.connections).toBe(0)
  },
  ROW_TIMEOUT_MS,
)

test(
  "a stop while a Codex session's start registers stops its live view before the session shuts down",
  async () => {
    useRowGuard(ROW_TIMEOUT_MS)
    const held = Promise.withResolvers<void>()
    let asked = false
    const run = await startReopenServer({
      sessionId: SESSION,
      args: ["--host", "codex"],
      env: (stateDirectory) => ({ PLUGIN_DATA: stateDirectory }),
      prepare: codexSession,
      awaitRegistration: false,
      onRequest: (method, path) => {
        if (method !== "POST" || path !== "/v1/interests/subscribe") return undefined
        asked = true
        return held.promise
      },
      releases,
    })
    releases.push(async () => held.resolve())
    const { broker, server, stderr, state } = run
    const servers = join(run.stateDirectory, "codex-servers", String(process.pid))
    const entries = async () =>
      (await readdir(servers).catch(() => [] as string[])).filter((name) => name.endsWith(".json"))
    await waitFor(async () => asked, "the first registration, held", state)
    await waitFor(async () => (await entries()).length === 1, "the server's entry", state)
    server.kill("SIGTERM")
    await waitFor(async () => (await entries()).length === 0, "the stop to have run", state)
    held.resolve()
    const exited = await serverExit(run, "the server's exit after SIGTERM")
    expect({ exited, stderr: stderr() }).toMatchObject({ exited: 0 })
    const relay = deliverSubject(SESSION)
    expect(
      broker.unsubscribed.filter((subject) => subject === CONTROL || subject === relay)[0],
    ).toBe(CONTROL)
  },
  ROW_TIMEOUT_MS,
)

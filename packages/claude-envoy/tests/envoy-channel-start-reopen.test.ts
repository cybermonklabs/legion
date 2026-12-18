// A connection that closes for good after the start's dial and before the start's flush reaches
// the server: neither Claude Code nor Codex starts a channel server again, so a start that failed
// here would leave the session without Envoy for its life. The connection is replaced instead, as
// one lost while the session runs is, and the session starts on the new one. nats.js closes a
// connection for good on a repeated authorization refusal under an nkey seed, which
// `FakeNatsServer.closeClients` sends; the hub stops answering PINGs as the start reads the
// listener's interests, the step before its flush, so the flush is waiting when the close lands.
import { beforeEach, expect, test } from "bun:test"
import { INBOUND_FIRST_OPEN_BOUND_MS } from "@legion/envoy-client/inbound-outage"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { settled } from "@legion/test-fixtures/wait"
import { nkeys } from "nats"
import { INBOUND_RESTORED_LINES, INBOUND_UNAVAILABLE_LINES } from "../src/inbound-outage-lines"
import { waitFor } from "./channel-session-harness"
import {
  codexSession,
  count,
  type ReopenServer,
  type ReopenServerOptions,
  ROW_TIMEOUT_MS,
  serverExit,
  startReopenServer,
} from "./reopen-server"

interface Host {
  readonly name: string
  readonly sessionId: string
  readonly args: readonly string[]
  readonly env: (stateDirectory: string) => Readonly<Record<string, string>>
  readonly prepare?: (stateDirectory: string) => Promise<void>
}

const HOSTS: readonly Host[] = [
  {
    name: "Claude Code",
    sessionId: "ses_start_reopen",
    args: [],
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: "ses_start_reopen",
      CLAUDE_PLUGIN_DATA: stateDirectory,
    }),
  },
  {
    name: "Codex",
    // A Codex thread id, in the shape Codex gives one.
    sessionId: "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5d",
    args: ["--host", "codex"],
    env: (stateDirectory) => ({ PLUGIN_DATA: stateDirectory }),
    prepare: codexSession("019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5d"),
  },
]

const CLOSED = "envoy-channel: the NATS connection closed for good (Authorization Violation)"
const GAVE_UP = "envoy-channel: gave up opening a new NATS connection"

const nothingLine = INBOUND_UNAVAILABLE_LINES.no_relay.line("\u0000")
const RECEIVES_NOTHING = nothingLine.slice(0, nothingLine.indexOf("\u0000"))
const RECEIVES_AGAIN = INBOUND_RESTORED_LINES.no_relay.line

// Every row keeps its own guard, `ROW_TIMEOUT_MS`, above the command's, and declares it for its
// waits (`useRowGuard`), so each wait ends at the row's deadline under that guard.
beforeEach(() => useRowGuard(ROW_TIMEOUT_MS))

async function startWithPendingFlush(host: Host): Promise<ReopenServer> {
  const seed = new TextDecoder().decode(nkeys.createUser().getSeed())
  const interests = `/v1/interests/${host.sessionId}`
  let pingsAtInterests: number | undefined
  const options: ReopenServerOptions = {
    sessionId: host.sessionId,
    args: host.args,
    nonce: "fake-nonce",
    env: (stateDirectory) => ({ ...host.env(stateDirectory), NATS_NKEY_SEED: seed }),
    ...(host.prepare === undefined ? {} : { prepare: host.prepare }),
    awaitRegistration: false,
    onRequest: (method, path, broker) => {
      if (method !== "GET" || path !== interests || pingsAtInterests !== undefined) return
      broker.answerPings = false
      pingsAtInterests = broker.pings
    },
  }
  const run = await startReopenServer(options)
  try {
    await whileRunning(
      run,
      "the start's flush to wait on the hub",
      async () => pingsAtInterests !== undefined && run.broker.pings > pingsAtInterests,
    )
    return run
  } catch (error) {
    await run.stop()
    throw error
  }
}

function whileRunning(
  run: ReopenServer,
  what: string,
  condition: () => Promise<boolean>,
): Promise<void> {
  return waitFor(
    async () => {
      if (run.server.exitCode !== null) {
        throw new Error(`the server exited while waiting for ${what}: ${run.state()}`)
      }
      return condition()
    },
    what,
    run.state,
  )
}

for (const host of HOSTS) {
  test(
    `${host.name}: a connection closed for good while the start's flush waits is replaced, the session starts on the new one and registers with its relay, and the server keeps running`,
    async () => {
      const run = await startWithPendingFlush(host)
      const { broker, stderr } = run
      try {
        broker.refuseConnects = true
        await broker.closeClients()
        await whileRunning(
          run,
          "the close taken up and a replacement dial refused",
          async () =>
            stderr().includes(`${CLOSED}; dialing a new one`) && stderr().includes(GAVE_UP),
        )
        // Nothing was registered. A registration with no relay subject is refused naming why,
        // and the session is not told that it receives nothing: until the session's first
        // accepted registration, that is the start race, held for its bound
        // (`INBOUND_FIRST_OPEN_BOUND_MS`).
        await whileRunning(run, "a registration refused naming why", async () =>
          stderr().includes(
            "because its relay subject could not be opened: Authorization Violation",
          ),
        )
        expect(count(stderr(), RECEIVES_NOTHING)).toBe(0)
        expect(run.sessions).toEqual([])

        // The hub admits again: the session registers with its relay on a new connection. It was
        // told nothing of the outage, so it is told nothing of its end.
        broker.refuseConnects = false
        broker.answerPings = true
        await whileRunning(
          run,
          "a registration with the relay on a new connection",
          async () =>
            run.deliveries.length > 0 &&
            run.relaySubscriptions() === 2 &&
            broker.liveConnections === 1,
        )
        expect(run.sessions.every((session) => session === host.sessionId)).toBe(true)
        expect(run.deliveries.at(-1)).toMatchObject({ consumer: true })
        expect(count(stderr(), RECEIVES_AGAIN)).toBe(0)
        expect(count(stderr(), RECEIVES_NOTHING)).toBe(0)
        const registered = run.deliveries.length
        await whileRunning(run, "a heartbeat after the registration", async () => {
          return run.deliveries.length > registered
        })
        expect(run.server.exitCode).toBeNull()
        expect(stderr()).not.toContain("channel server failed")

        // The control of the counts above: the same outage after the session's first accepted
        // registration is no start race. The hub closes the connection for good and refuses each
        // dial for a while, so a registration finds no relay subject and the session is told at
        // once: the row holds the delay from the close to that notice under a quarter of the start
        // race's bound, so a loss held as the start race fails here. The hub admits again, and the
        // accepted registration tells the session that it receives again.
        broker.refuseConnects = true
        await broker.closeClients()
        const closedAt = performance.now()
        await whileRunning(
          run,
          "the lost relay told",
          async () => count(stderr(), RECEIVES_NOTHING) === 1,
        )
        expect(
          performance.now() - closedAt,
          "the delay in ms from the close to the lost relay told",
        ).toBeLessThan(INBOUND_FIRST_OPEN_BOUND_MS / 4)
        broker.refuseConnects = false
        await whileRunning(run, "the relay's return told", async () => {
          return count(stderr(), RECEIVES_AGAIN) === 1
        })
        expect(count(stderr(), RECEIVES_NOTHING)).toBe(1)
      } finally {
        await run.stop()
      }
    },
    ROW_TIMEOUT_MS,
  )

  test(
    `${host.name}: a stop while that replacement is dialed ends the dial, and the server exits 0 leaving no connection open`,
    async () => {
      const run = await startWithPendingFlush(host)
      const { broker, server, stderr } = run
      try {
        broker.refuseConnects = true
        await broker.closeClients()
        await whileRunning(
          run,
          "the close taken up and a replacement dial refused",
          async () =>
            stderr().includes(`${CLOSED}; dialing a new one`) && stderr().includes(GAVE_UP),
        )
        // The hub turns from refusing each dial to holding the next one. A dial it greeted while it
        // refused can have its CONNECT on the way as it turns. Were refusals lifted first, that
        // CONNECT would be admitted, and with PINGs unanswered (`startWithPendingFlush`) its
        // handshake would wait out the dial's own timeout (`NATS_DIAL_TIMEOUT_MS`, 10 s) before the
        // held dial came. So the hub holds first, and stops refusing only once no dial it greeted is
        // left open. The row turns as the hub greets a dial, before that dial's CONNECT can arrive,
        // so each run meets that dial.
        const greetedAt = broker.connections
        await settled(
          "a dial the hub greets while it refuses",
          broker.until(() => broker.connections > greetedAt),
        )
        const acceptedAt = broker.connections
        broker.holdNext()
        await whileRunning(
          run,
          "each dial the hub greeted refused and closed",
          async () => broker.liveConnections === broker.heldConnections,
        )
        broker.refuseConnects = false
        await whileRunning(run, "a replacement dial in flight", async () => {
          if (broker.liveConnections > broker.heldConnections) {
            throw new Error(
              `a dial the hub does not hold is open after it stopped refusing: its CONNECT is admitted, so the stop would meet that dial's handshake rather than the held dial: ${run.state()}`,
            )
          }
          return broker.connections > acceptedAt
        })

        server.kill("SIGTERM")
        const exited = await serverExit(run, "the server's exit after SIGTERM")
        await run.stderrEnded
        expect({ exited, stderr: stderr() }).toMatchObject({ exited: 0 })
        expect(stderr()).not.toContain("channel server failed")
        expect(run.sessions).toEqual([])
        broker.release()
        await waitFor(
          async () => broker.liveConnections === 0,
          "no connection left open",
          run.state,
        )
      } finally {
        await run.stop()
      }
    },
    ROW_TIMEOUT_MS,
  )
}

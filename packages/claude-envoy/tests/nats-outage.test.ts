import { afterAll, beforeAll, describe, expect, test } from "bun:test"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { RelayHeader } from "@legion/envoy-client/relay-frame"
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "@legion/envoy-client/test/nats-server"
import { startStallProxy } from "@legion/envoy-client/test/stall-proxy"
import { steppedDialClock } from "@legion/envoy-client/test/stepped-dial-clock"
import { until } from "@legion/test-fixtures/wait"
import { headers, type NatsConnection } from "@nats-io/nats-core"
import { connect } from "@nats-io/transport-node"
import { dialChannelNats } from "../src/channel-connection"
import { startChannelSession } from "../src/envoy-channel-server"
import { SessionIdentity } from "../src/session-identity"
import {
  deliveryRaw,
  directSubject,
  FakeNotifier,
  recordingClient,
  sessionOptions,
  useScratchState,
} from "./channel-session-harness"

const SESSION = "ses_claude"
const serverDirectory = useNatsServerDirectory()
const makeState = useScratchState()
const { LEGION_E2E } = process.env

async function offerUntilReceived(listener: NatsConnection): Promise<void> {
  const head = headers()
  head.set(RelayHeader.subject, directSubject)
  head.set(RelayHeader.streamSeq, "1")
  head.set(RelayHeader.streamID, "stream-1")
  head.set(RelayHeader.delivered, "1")
  head.set(RelayHeader.storedAt, new Date().toISOString())
  const reply = "_INBOX.outage.reply"
  const answers = listener.subscribe(reply)
  const received = Promise.withResolvers<void>()
  void (async () => {
    for await (const answer of answers) if (answer.string() === "received") received.resolve()
  })()
  let isReceived = false
  void received.promise.then(() => {
    isReceived = true
  })
  await until("the session's receipt of the waiting message", async () => {
    if (isReceived) return true
    listener.publish(deliverSubject(SESSION), deliveryRaw, { headers: head, reply })
    await listener.flush()
    await Bun.sleep(50)
    return isReceived
  })
  answers.unsubscribe()
}

describe.skipIf(LEGION_E2E !== "1")("a session whose NATS connection is gone", () => {
  const server = natsServer(serverDirectory)
  beforeAll(() => server.start(natsHookDeadline(NATS_START_HOOK_MS)))
  afterAll(() => server.stop(natsHookDeadline(NATS_STOP_HOOK_MS)))

  test("accepted registrations do not hide it: the log tells it after 60 s and at its end, the conversation shows the waiting message alone, and a stop in the gap tells nothing", async () => {
    const proxy = await startStallProxy(server.url.slice("nats://".length))
    const listener = await connect({ servers: [server.url] })
    const stepped = steppedDialClock()
    const lines: string[] = []
    const calls: string[] = []
    const notifier = new FakeNotifier()
    const ending = new AbortController()
    const dialled = await dialChannelNats(
      {
        natsUrls: [proxy.url],
        natsServersSetting: "ENVOY_NATS_URL",
        natsCredential: { kind: "none" },
      },
      () => SESSION,
      "outage",
      (text) => lines.push(text),
      connect,
      ending.signal,
      undefined,
      { clock: stepped.clock },
    )
    const channel = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), makeState(), {
        connection: dialled.connection,
        client: recordingClient(calls),
        notifier,
        heartbeatMs: 20,
      }),
    )
    try {
      const registrations = () => calls.filter((call) => call.startsWith("subscribe")).length
      proxy.stallNext(1_000)
      const before = proxy.connections.length
      proxy.cut()
      await until("the first redial", () => proxy.connections.length > before)
      const registered = registrations()
      await until("three more registrations", () => registrations() >= registered + 3)
      expect(lines).toEqual([])
      stepped.pass(60_000)
      const told = registrations()
      await until("three registrations after 60 s", () => registrations() >= told + 3)
      expect(lines).toEqual([
        expect.stringContaining(`the session ${SESSION} has had no NATS connection for 60 s`),
      ])
      proxy.stallNext(-1_000)
      proxy.cut()
      await offerUntilReceived(listener)
      await until("the line of the end", () => lines.length === 2)
      expect(lines[1]).toContain(`the session ${SESSION} has a NATS connection again`)
      await until("the message to be shown", () => notifier.notifications.length > 0)
      expect(notifier.notifications).toHaveLength(1)
      proxy.stallNext(1_000)
      proxy.cut()
      await until("the wait of 60 s", () => stepped.armed().includes(60_000))
      dialled.stop()
      expect(stepped.armed()).toEqual([])
      proxy.stallNext(-1_000)
      proxy.cut()
    } finally {
      ending.abort()
      await channel.shutdown()
      await dialled.connection.close()
      await listener.close()
      await proxy.close()
    }
  })
})

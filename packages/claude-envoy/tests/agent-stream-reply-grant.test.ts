import { afterAll, beforeAll, describe, test } from "bun:test"
import { natsConnectionOptions } from "@legion/envoy-client/nats-connection"
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServerWithConfig,
  sessionGrantConfig,
  useNatsServerDirectory,
} from "@legion/envoy-client/test/nats-server"
import { runReplayGrantScenario } from "@legion/envoy-client/test/replay-grant-scenario"
import { settled } from "@legion/test-fixtures/wait"
import { connect, type NatsConnection, nkeys } from "nats"
import type { ModEvent } from "../hooks/mod-protocol"
import { startAgentStream } from "../src/agent-stream-runner"
import type { ModLink } from "../src/mod-link"

const testKeys: { createUser(): { getSeed(): Uint8Array; getPublicKey(): string } } = nkeys

const serverDirectory = useNatsServerDirectory()

const SESSION = "0c3b6f6e-0000-4000-8000-0000000000aa"

const { LEGION_E2E } = process.env

function silentLink(): { readonly link: ModLink; readonly close: () => void } {
  const ending = Promise.withResolvers<void>()
  const events: AsyncIterableIterator<ModEvent> = {
    next: async () => {
      await ending.promise
      return { done: true, value: undefined }
    },
    [Symbol.asyncIterator]() {
      return this
    },
  }
  const link: ModLink = {
    close: async () => ending.resolve(),
    connected: () => false,
    events,
    onConnected: () => undefined,
    onSessionId: () => undefined,
    request: () => Promise.reject(new Error("no mod speaks on this link")),
    sessionId: () => SESSION,
    socketPath: "/scratch/claude-envoy-reply-grant.sock",
  }
  return { close: () => ending.resolve(), link }
}

describe.skipIf(LEGION_E2E !== "1")("the replay answer under a session's own NATS grant", () => {
  const sessionUser = testKeys.createUser()
  const requesterUser = testKeys.createUser()
  const server = natsServerWithConfig(
    serverDirectory,
    sessionGrantConfig({
      requesterKey: requesterUser.getPublicKey(),
      sessionID: SESSION,
      sessionKey: sessionUser.getPublicKey(),
    }),
  )
  const open: NatsConnection[] = []

  beforeAll(() => server.start(natsHookDeadline(NATS_START_HOOK_MS)), NATS_START_HOOK_MS)
  afterAll(async () => {
    const deadline = natsHookDeadline(NATS_STOP_HOOK_MS)
    for (const connection of open) await connection.close()
    await server.stop(deadline)
  }, NATS_STOP_HOOK_MS)

  test("answers a replay asked on its own reply prefix, and nothing on nats.go's request inbox", async () => {
    const decoder = new TextDecoder()
    const session = await connect({
      ...natsConnectionOptions({
        name: "claude-envoy-reply-grant",
        credential: {
          kind: "seed",
          seed: { source: "the row's session user", value: decoder.decode(sessionUser.getSeed()) },
        },
        servers: [server.url],
      }),
      reconnect: false,
    })
    open.push(session)
    const requester = await connect({
      ...natsConnectionOptions({
        name: "claude-envoy-reply-grant-requester",
        credential: {
          kind: "seed",
          seed: {
            source: "the row's requester user",
            value: decoder.decode(requesterUser.getSeed()),
          },
        },
        servers: [server.url],
      }),
      reconnect: false,
    })
    open.push(requester)
    const mod = silentLink()
    const runner = startAgentStream({
      connection: session,
      followsSessionId: false,
      link: mod.link,
      sessionId: SESSION,
      warn: () => undefined,
    })
    try {
      await settled(
        "the broker to accept the session's stream control subscription",
        session.flush(),
      )
      await runReplayGrantScenario({ requester, server, sessionID: SESSION })
    } finally {
      runner.stop()
      mod.close()
    }
  }, 10_000)
})
